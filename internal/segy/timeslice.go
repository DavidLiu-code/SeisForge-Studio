package segy

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"
)

type TimeSliceBlockStats struct {
	CacheHit     bool
	BlockStart   int
	BlockEnd     int
	Duration     time.Duration
	BlockSamples int
}

type timeSlab struct {
	start, end int
	values     []float32 // sample-major: [sample-start][validTrace]
}

func (s *timeSlab) at(sample, traceCount int) []float32 {
	off := (sample - s.start) * traceCount
	return s.values[off : off+traceCount]
}

type slabLoad struct {
	done chan struct{}
	slab *timeSlab
	err  error
}

// TimeSliceCache stores small sample slabs rather than isolated time slices.
// A single disk pass therefore feeds many neighboring slider positions.
type TimeSliceCache struct {
	file         *File
	geom         *GeometryIndex
	axis         *TraceSampleClock
	diffFile     *File
	diffTraces   []int64
	blockSamples int
	maxBlocks    int
	workers      int

	mu      sync.Mutex
	blocks  map[int]*timeSlab
	lru     []int
	loading map[int]*slabLoad
}

func NewTimeSliceCache(f *File, g *GeometryIndex) *TimeSliceCache {
	n := len(g.TraceNumbers)
	// Target ~32 MiB per slab, bounded to 4..32 samples. Three slabs per
	// volume retain current + previous + next during bidirectional prefetch.
	bs := 32
	if n > 0 {
		maxS := (32 << 20) / (n * 4)
		switch {
		case maxS >= 32:
			bs = 32
		case maxS >= 16:
			bs = 16
		case maxS >= 8:
			bs = 8
		default:
			bs = 4
		}
	}
	workers := runtime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	if workers > 16 {
		workers = 16
	}
	return &TimeSliceCache{file: f, geom: g, blockSamples: bs, maxBlocks: 3, workers: workers,
		blocks: make(map[int]*timeSlab), loading: make(map[int]*slabLoad)}
}

// NewAlignedTimeSliceCache indexes slabs on the physical reference axis of a
// volume. Existing callers of NewTimeSliceCache keep their local-index API.
func NewAlignedTimeSliceCache(f *File, g *GeometryIndex, axis TraceSampleClock) *TimeSliceCache {
	c := NewTimeSliceCache(f, g)
	c.axis = &axis
	return c
}

// NewAlignedDifferenceTimeSliceCache samples A−B in float64 before the final
// time-slice raster conversion. tracesB is immutable in A's geometry order;
// a negative entry means there is no unique corresponding B trace.
func NewAlignedDifferenceTimeSliceCache(a, b *File, g *GeometryIndex, axis TraceSampleClock, tracesB []int64) *TimeSliceCache {
	c := NewAlignedTimeSliceCache(a, g, axis)
	c.diffFile, c.diffTraces = b, tracesB
	c.maxBlocks = 1 // The Compare view already owns each side's three slabs.
	return c
}

func (c *TimeSliceCache) sampleCount() int {
	if c.axis != nil {
		return c.axis.SampleCount
	}
	return c.file.Info.SamplesPerTrace
}

func (c *TimeSliceCache) BlockSamples() int { return c.blockSamples }

func (c *TimeSliceCache) blockStart(sample int) int {
	if sample < 0 {
		sample = 0
	}
	return (sample / c.blockSamples) * c.blockSamples
}

func (c *TimeSliceCache) touchLocked(start int) {
	out := c.lru[:0]
	for _, v := range c.lru {
		if v != start {
			out = append(out, v)
		}
	}
	c.lru = append(out, start)
	for len(c.lru) > c.maxBlocks {
		evict := c.lru[0]
		c.lru = c.lru[1:]
		delete(c.blocks, evict)
	}
}

func (c *TimeSliceCache) GetSliceCached(sample int) ([]float32, bool) {
	if sample < 0 || sample >= c.sampleCount() {
		return nil, false
	}
	start := c.blockStart(sample)
	c.mu.Lock()
	slab := c.blocks[start]
	if slab != nil {
		c.touchLocked(start)
	}
	c.mu.Unlock()
	if slab == nil || sample < slab.start || sample > slab.end {
		return nil, false
	}
	return slab.at(sample, len(c.geom.TraceNumbers)), true
}

func (c *TimeSliceCache) GetSlice(sample int) ([]float32, TimeSliceBlockStats, error) {
	started := time.Now()
	if sample < 0 || sample >= c.sampleCount() {
		return nil, TimeSliceBlockStats{}, errors.New("time-slice sample out of range")
	}
	if v, ok := c.GetSliceCached(sample); ok {
		s := c.blockStart(sample)
		end := s + c.blockSamples - 1
		if end >= c.sampleCount() {
			end = c.sampleCount() - 1
		}
		return v, TimeSliceBlockStats{CacheHit: true, BlockStart: s, BlockEnd: end, Duration: time.Since(started), BlockSamples: end - s + 1}, nil
	}
	bs := c.blockStart(sample)

	c.mu.Lock()
	if existing := c.loading[bs]; existing != nil {
		c.mu.Unlock()
		<-existing.done
		if existing.err != nil {
			return nil, TimeSliceBlockStats{}, existing.err
		}
		// A burst of other requests can evict the completed block between
		// closing done and waking this waiter. The joined load already owns
		// the immutable result; use it instead of looking it up again.
		v := existing.slab.at(sample, len(c.geom.TraceNumbers))
		return v, TimeSliceBlockStats{CacheHit: true, BlockStart: existing.slab.start, BlockEnd: existing.slab.end, Duration: time.Since(started), BlockSamples: existing.slab.end - existing.slab.start + 1}, nil
	}
	load := &slabLoad{done: make(chan struct{})}
	c.loading[bs] = load
	c.mu.Unlock()

	slab, err := c.loadBlock(bs)
	c.mu.Lock()
	load.slab, load.err = slab, err
	delete(c.loading, bs)
	if err == nil {
		c.blocks[bs] = slab
		c.touchLocked(bs)
	}
	close(load.done)
	c.mu.Unlock()
	if err != nil {
		return nil, TimeSliceBlockStats{}, err
	}
	return slab.at(sample, len(c.geom.TraceNumbers)), TimeSliceBlockStats{CacheHit: false, BlockStart: slab.start, BlockEnd: slab.end, Duration: time.Since(started), BlockSamples: slab.end - slab.start + 1}, nil
}

func (c *TimeSliceCache) loadBlock(start int) (*timeSlab, error) {
	if err := c.file.checkAmplitudeFormat(); err != nil {
		return nil, err
	}
	end := start + c.blockSamples - 1
	if end >= c.sampleCount() {
		end = c.sampleCount() - 1
	}
	if start < 0 || start > end {
		return nil, errors.New("invalid time slab")
	}
	ns := end - start + 1
	ntr := len(c.geom.TraceNumbers)
	if ntr == 0 {
		return nil, errors.New("empty geometry index")
	}
	if c.diffFile != nil && len(c.diffTraces) != ntr {
		return nil, errors.New("difference time slice trace pairs do not match geometry")
	}
	values := make([]float32, ns*ntr)
	jobs := make(chan int, c.workers*4)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	bps := c.file.Info.BytesPerSample
	for w := 0; w < c.workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw := make([]byte, ns*bps)
			setErr := func(err error) {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
			}
			for i := range jobs {
				tr := c.geom.TraceNumbers[i]
				if c.diffFile != nil {
					v, err := ReadVolumeDifferenceWindow(c.file, c.diffFile, *c.axis, tr, c.diffTraces[i], start, end)
					if err != nil {
						setErr(err)
						continue
					}
					for s, x := range v {
						values[s*ntr+i] = float32(x)
					}
					continue
				}
				localFirst, localLast, outputOffset := start, end, 0
				if c.axis != nil {
					clock, err := c.file.ExportTraceSampleClock(tr)
					if err != nil {
						setErr(err)
						continue
					}
					var ok bool
					outputOffset, localFirst, localLast, ok = volumeClockWindow(*c.axis, clock, start, end)
					if !ok || outputOffset != 0 || localLast-localFirst+1 != ns {
						for s := 0; s < ns; s++ {
							values[s*ntr+i] = float32(math.NaN())
						}
					}
					if !ok {
						continue
					}
				}
				count := localLast - localFirst + 1
				off := c.file.Info.DataStart + tr*c.file.Info.TraceBytes + 240 + int64(localFirst*bps)
				if _, err := c.file.f.ReadAt(raw[:count*bps], off); err != nil {
					setErr(err)
					continue
				}
				for s := 0; s < count; s++ {
					values[(s+outputOffset)*ntr+i] = float32(decodeSample(raw[s*bps:(s+1)*bps], c.file.Info.FormatCode, c.file.Info.Endian))
				}
			}
		}()
	}
	for i := 0; i < ntr; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return &timeSlab{start: start, end: end, values: values}, nil
}

// Prefetch asynchronously warms the block containing sample. Duplicate loads
// are coalesced by GetSlice.
func (c *TimeSliceCache) Prefetch(sample int) {
	if sample < 0 || sample >= c.sampleCount() {
		return
	}
	if _, ok := c.GetSliceCached(sample); ok {
		return
	}
	go func() { _, _, _ = c.GetSlice(sample) }()
}

func (c *TimeSliceCache) String() string {
	return fmt.Sprintf("%d-sample slabs, %d blocks, %d workers", c.blockSamples, c.maxBlocks, c.workers)
}
