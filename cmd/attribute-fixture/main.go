// attribute-fixture writes deterministic public-only desktop acceptance data.
package main

import (
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/DavidLiu-code/SeisForge-Studio/internal/testsegy"
)

const samples, dtMS = 501, 2

type position struct{ il, xl int }

func points(single bool) []position {
	var out []position
	for il := 1870; il <= 1874; il++ {
		for xl := 400; xl <= 500; xl++ {
			if xl == 446 || (il == 1873 && xl == 472) {
				continue // genuine absent geometry, not a zero-filled trace
			}
			out = append(out, position{il, xl})
		}
		if single {
			break
		}
	}
	return out
}

func reference(p position) int { return 1100 + 10*(p.il-1870) + 2*(p.xl-400) }

func writeSection(path string, p []position, delay int, gain float64) error {
	head := make([]testsegy.TraceHeader, len(p))
	for i, v := range p {
		head[i] = testsegy.TraceHeader{Inline: int32(v.il), Crossline: int32(v.xl), CDP: int32(i + 1),
			DelayMS: delay, SampleCount: samples, SampleIntervalUS: 1000 * dtMS}
	}
	wavelet := func(t, width float64) float64 {
		z := t / width
		return (1 - 2*z*z) * math.Exp(-z*z)
	}
	return testsegy.Write(path, testsegy.Options{Rows: 1, Cols: len(p), Samples: samples, SampleIntervalUS: 1000 * dtMS, TraceHeaders: head,
		SampleValue: func(i, k int) float32 {
			v := p[i]
			if v.xl == 450 {
				return 0
			} // live trace with genuinely zero amplitude
			ms := delay + k*dtMS
			if v.xl == 451 && ms >= 1180 && ms <= 1190 {
				return float32(math.NaN())
			}
			t := float64(ms - reference(v))
			weak := .28 + .46*math.Exp(-math.Pow(float64(v.xl-475)/7, 2)-math.Pow(float64(v.il-1873)/1.1, 2))
			return float32(gain * (1.7*wavelet(t, 5) + weak*wavelet(t-14, 3) - .48*wavelet(t-122, 13) + .08*math.Sin(2*math.Pi*25*float64(ms)/1000)))
		}})
}

func writeLayer(path string, p []position) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	err = w.Write([]string{"horizon", "inline", "crossline", "time_ms"})
	for i := len(p) - 1; err == nil && i >= 0; i-- { // deliberately not in file trace order
		v := p[i]
		if v.il == 1872 && v.xl == 470 {
			continue
		} // a real missing layer point
		fields := []string{"Coal top", strconv.Itoa(v.il), strconv.Itoa(v.xl), strconv.Itoa(reference(v))}
		err = w.Write(fields)
		if err == nil {
			fields[0], fields[3] = "Weak reflection below top", strconv.Itoa(reference(v)+24)
			err = w.Write(fields)
		}
	}
	w.Flush()
	return errors.Join(err, w.Error(), f.Close())
}

func run(out string) error {
	if out == "" {
		return errors.New("请使用 -out 指定生成夹具的目录")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		return err
	}
	files := []string{"SyntheticAttributesA.sgy", "SyntheticAttributesHalfB.sgy", "SyntheticAttributes2D.sgy", "SyntheticAttributeHorizons.csv"}
	for i, s := range files {
		files[i] = filepath.Join(out, s)
		if _, err := os.Lstat(files[i]); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("目标已存在或不可访问：%s", files[i])
		}
	}
	p := points(false)
	if err := writeSection(files[0], p, 800, 1); err != nil {
		return err
	}
	if err := writeSection(files[1], p, 804, .5); err != nil {
		return err
	}
	if err := writeSection(files[2], points(true), 800, 1); err != nil {
		return err
	}
	if err := writeLayer(files[3], p); err != nil {
		return err
	}
	for _, path := range files {
		fmt.Println(path)
	}
	return nil
}

func main() {
	out := flag.String("out", "", "output directory for synthetic SEG-Y and CSV")
	flag.Parse()
	if err := run(*out); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
