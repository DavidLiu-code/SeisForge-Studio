//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	d "github.com/DavidLiu-code/SeisForge-Studio/internal/display"
	"github.com/DavidLiu-code/SeisForge-Studio/internal/segy"
)

type profileLocation struct {
	DataID, Domain string
	Mode           int
	Line, IL, XL   int32
	Trace, TimeUS  int64
	Geometry       bool
	X, Y           d.Range // native cross-axis and absolute vertical values
}

type profileDisplayTemplate struct {
	Size      profileSizeDraftWire
	Fixed     *profileSizeDraftWire
	Colors    [3]*d.ColorMapping
	Domains   [3]string
	LinkAB    bool
	LinkDelta bool
	Mode      int
	Panels    int // explicit choice for parallel templates, zero in older preferences
	Opacity   float64
	Wave      poststackWaveStyle
}

// The user configuration contains only presentation settings and salted-by-
// identity hashes, never absolute paths or seismic amplitudes.
type profileSizeDraftWire struct {
	Mode             d.SectionSizing
	XUnit, YUnit     int
	X, Y             d.Range
	ChangeX, ChangeY bool
}

func profileSizeWire(s profileSizeDraft) profileSizeDraftWire {
	return profileSizeDraftWire{s.mode, s.xUnit, s.yUnit, s.x, s.y, s.changeX, s.changeY}
}
func (s profileSizeDraftWire) draft(line int32) profileSizeDraft {
	return profileSizeDraft{mode: s.Mode, line: line, xUnit: s.XUnit, yUnit: s.YUnit, x: s.X, y: s.Y, changeX: s.ChangeX, changeY: s.ChangeY}
}

type profileLocalPreferences struct {
	Version   int
	Bookmarks []profileLocation
	Templates []profileDisplayTemplate
}

var profilePins = map[uintptr]profileLocation{}
var profilePinIdentity = map[uintptr]string{} // hot paint need not query source metadata
var profilePinStatusText = map[uintptr]string{}
var profilePinStatusVersion = map[uintptr]profilePinVersion{}
var profilePrefs profileLocalPreferences
var profilePrefsLoaded bool

type profilePinVersion struct {
	files           [2]*segy.File
	filterID        uint64
	filterCommitted bool
}

func profilePrefsPath() string { return filepath.Join(licenseDirectory(), "profile_review_v1.json") }

func profileGetPrefs() *profileLocalPreferences {
	if profilePrefsLoaded {
		return &profilePrefs
	}
	profilePrefsLoaded = true
	if raw, err := os.ReadFile(profilePrefsPath()); err == nil && len(raw) <= 512<<10 {
		if json.Unmarshal(raw, &profilePrefs) != nil || profilePrefs.Version != 1 {
			profilePrefs = profileLocalPreferences{}
		}
	}
	profilePrefs.Version = 1
	if len(profilePrefs.Bookmarks) > 12 {
		profilePrefs.Bookmarks = profilePrefs.Bookmarks[:12]
	}
	if len(profilePrefs.Templates) > 4 {
		profilePrefs.Templates = profilePrefs.Templates[:4]
	}
	return &profilePrefs
}

func profileSavePrefs() error {
	path := profilePrefsPath()
	raw, err := json.MarshalIndent(profilePrefs, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "profile-review-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	r, _, err := displayMoveFile.Call(uintptr(unsafe.Pointer(u16(f.Name()))), uintptr(unsafe.Pointer(u16(path))), 0x9)
	if r == 0 {
		return err
	}
	return nil
}

func profileDataID(v profileViewport) string {
	if v.file == nil {
		return ""
	}
	fi, err := v.file.SourceFileInfo()
	if err != nil {
		return ""
	}
	il, xl := 0, 0
	if v.owner == compareHwnd && compareTD != nil && compareTD.ga != nil {
		il, xl = compareTD.ga.InlineByte, compareTD.ga.CrosslineByte
	}
	id := fmt.Sprintf("%s\n%d/%d/%d/%d/%d/%d", strings.ToLower(filepath.Clean(v.file.Info.Path)), fi.Size(), fi.ModTime().UnixNano(), v.file.Info.TraceCount, v.file.Info.SamplesPerTrace, il, xl)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
}

func profileStatus(owner uintptr, text string) {
	if owner == compareHwnd {
		setText(cc.status, text)
	} else if owner == hwnd {
		setText(statusLabel, text)
	}
}

func profilePhysicalFiles(owner uintptr) [2]*segy.File {
	if owner == compareHwnd && compareTD != nil {
		return [2]*segy.File{compareTD.fa, compareTD.fb}
	}
	return [2]*segy.File{sf, nil}
}

func profileTraceClock(file *segy.File, trace int64) (segy.PhysicalSampleClock, error) {
	return file.PhysicalTraceClock(trace)
}

func profileMarkerSample(clock segy.PhysicalSampleClock, timeUS int64) (int, bool) {
	if clock.IntervalUS <= 0 || clock.SampleCount < 1 {
		return 0, false
	}
	delta := timeUS - clock.OriginUS
	n := int64(clock.IntervalUS)
	if delta < 0 || delta%n != 0 || delta/n >= int64(clock.SampleCount) {
		return 0, false
	}
	return int(delta / n), true
}

func profilePick(owner uintptr, x, y int) (profileLocation, error) {
	v, err := profileNativeViewport(owner, nil)
	if err != nil {
		return profileLocation{}, err
	}
	p := profileLocation{DataID: profileDataID(v), Domain: v.domain, Mode: v.lineMode, Line: v.line, X: v.x.View, Y: v.y.View}
	if p.DataID == "" {
		return p, fmt.Errorf("无法核实资料身份")
	}
	sourceSide := 0
	if owner == compareHwnd {
		panel := profileCompareAnchorPanel(x, y)
		raw, err := compareTraceSelectionAt(panel, x, y)
		if err != nil {
			return p, err
		}
		if len(raw.Targets) == 0 {
			return p, fmt.Errorf("此处没有真实道")
		}
		t := raw.Targets[0]
		if t.Role == "B" {
			sourceSide = 1
		}
		p.IL, p.XL, p.Geometry, p.Trace = t.Inline, t.Crossline, t.HasGeometry, t.Trace
		p.TimeUS = int64(math.Round(raw.Anchor.MarkerTimeUS))
		if p.Geometry && compareTD != nil && compareTD.ga != nil {
			if pos, ok := compareTD.ga.TraceAt(p.IL, p.XL); ok {
				p.Trace = pos
			}
		}
		if !raw.Anchor.HasMarkerTime {
			f := profilePhysicalFiles(owner)[sourceSide]
			clock, e := profileTraceClock(f, t.Trace)
			if e != nil {
				return p, e
			}
			p.TimeUS = clock.OriginUS + int64(t.MarkerSample)*int64(clock.IntervalUS)
		} else {
			f := profilePhysicalFiles(owner)[sourceSide]
			clock, e := profileTraceClock(f, t.Trace)
			if e != nil {
				return p, e
			}
			delta := int64(math.Round(float64(p.TimeUS-clock.OriginUS) / float64(clock.IntervalUS)))
			p.TimeUS = clock.OriginUS + delta*int64(clock.IntervalUS)
		}
	} else {
		plot := seismicMainLayout().Plot
		if !displayWithin(plot, x, y) {
			return p, fmt.Errorf("请在剖面内钉点")
		}
		w, h := rectWH(plot)
		fx := float64(x-int(plot.Left)) / float64(max(1, w-1))
		fy := float64(y-int(plot.Top)) / float64(max(1, h-1))
		rx, ry := seismicMainReverse()
		if rx {
			fx = 1 - fx
		}
		if ry {
			fy = 1 - fy
		}
		pos := v.x.View.At(fx)
		if n, ok := displayMainNativeAtFraction(fx); ok {
			pos = n
		}
		step := float64(maxInt64(1, v.traceStep))
		p.Trace = v.traceStart - 1 + int64(math.Round((pos-float64(v.traceStart))/step)*step)
		s := lastStats.SampleStart + int(math.Round(fy*float64(lastStats.SampleEnd-lastStats.SampleStart)))
		clock, e := profileTraceClock(v.file, p.Trace)
		if e != nil {
			return p, e
		}
		p.TimeUS = clock.OriginUS + int64(s)*int64(clock.IntervalUS)
	}
	return p, nil
}

func profilePinTraceIndices(owner uintptr, p profileLocation) (traces [2]int64) {
	traces = [2]int64{-1, -1}
	if !p.Geometry || owner != compareHwnd || compareTD == nil {
		traces[0] = p.Trace
		return
	}
	for i, g := range [2]*segy.GeometryIndex{compareTD.ga, compareTD.gb} {
		if i == 1 && (!compareActiveB() || !compareDifferenceGeometryKnown(compareTD)) {
			break
		}
		if g == nil {
			continue
		}
		if g.DuplicateCount > 0 {
			ids, coords, line, err := g.NumericLineTraceNumbers(0, p.IL)
			if err != nil || line != p.IL {
				continue
			}
			for j, coord := range coords {
				if coord != p.XL {
					continue
				}
				if traces[i] >= 0 {
					traces[i] = -1
					break
				}
				traces[i] = ids[j]
			}
		} else if tr, ok := g.TraceAt(p.IL, p.XL); ok {
			traces[i] = tr
		}
	}
	return
}

func profilePinnedValues(owner uintptr, p profileLocation) (values [3]float64) {
	values = [3]float64{math.NaN(), math.NaN(), math.NaN()}
	traces := profilePinTraceIndices(owner, p)
	for side, f := range profilePhysicalFiles(owner) {
		trace := traces[side]
		if f == nil || trace < 0 {
			continue
		}
		clock, err := profileTraceClock(f, trace)
		i, ok := profileMarkerSample(clock, p.TimeUS)
		if err != nil || !ok {
			continue
		}
		var row []float64
		if owner == compareHwnd && viewFilter.active[side].Enabled {
			frame := committedViewFilter()
			if frame == nil {
				continue
			}
			row, err = frame.rows[side].read(trace, i, i)
		} else {
			row, err = f.ReadTraceWindow(trace, i, i)
		}
		if err == nil && len(row) > 0 && seismicFinite(row[0]) {
			values[side] = row[0]
		}
	}
	if both := values[0] - values[1]; seismicFinite(both) {
		values[2] = both
	}
	return
}

func profileSetPin(owner uintptr, p profileLocation) {
	profilePins[owner] = p
	profilePinIdentity[owner] = profileSourceName(owner)
	delete(profilePinStatusVersion, owner)
	profileStatus(owner, profilePinnedStatus(owner))
	if owner == compareHwnd {
		invalidateCompareOverlayAll()
	} else {
		pInvalidateRect.Call(owner, 0, 0)
	}
}

func profilePinnedStatus(owner uintptr) string {
	p, ok := profilePins[owner]
	if !ok || profilePinIdentity[owner] != profileSourceName(owner) {
		return ""
	}
	version := profilePinVersion{files: profilePhysicalFiles(owner)}
	if owner == compareHwnd {
		version.filterID, version.filterCommitted = viewFilter.id, committedViewFilter() != nil
	}
	if old, ok := profilePinStatusVersion[owner]; ok && old == version {
		return profilePinStatusText[owner]
	}
	values := profilePinnedValues(owner, p)
	format := func(v float64) string {
		if !seismicFinite(v) {
			return "—"
		}
		return d.FormatCompactNumber(v)
	}
	pos := fmt.Sprintf("物理道 %d", p.Trace+1)
	if p.Geometry {
		pos = fmt.Sprintf("IL %d / XL %d", p.IL, p.XL)
	}
	text := fmt.Sprintf("钉点 %s · %.9g ms · A %s · B %s · A−B %s", pos, float64(p.TimeUS)/1000, format(values[0]), format(values[1]), format(values[2]))
	profilePinStatusText[owner], profilePinStatusVersion[owner] = text, version
	return text
}

func profileSourceName(owner uintptr) string {
	if owner == compareHwnd {
		return compareAPath
	}
	if owner == hwnd && sf != nil {
		return sf.Info.Path
	}
	return ""
}

func profilePaintPinnedPoint(dc uintptr) {
	p, ok := profilePins[compareHwnd]
	if !ok || profilePinIdentity[compareHwnd] != profileSourceName(compareHwnd) || p.Mode != compareMode || p.Line != compareLineCoord {
		return
	}
	x := float64(p.Trace + 1)
	if p.Geometry {
		x = float64(p.XL)
		if p.Mode == 1 {
			x = float64(p.IL)
		}
	}
	dt := compareDtAUS
	if dt <= 0 && compareTD != nil && compareTD.fa != nil {
		dt = compareTD.fa.Info.SampleIntervalUS
	}
	if dt <= 0 && sf != nil {
		dt = sf.Info.SampleIntervalUS
	}
	if dt <= 0 {
		return
	}
	s := (float64(p.TimeUS) - seismicCompareTimeMS(0, 0)*1000) / float64(dt)
	for _, j := range profileCompareVisiblePanels() {
		if sx, sy, found := comparePixelAtWorld(j, x, s); found {
			drawHomeLine(dc, sx-6, sy, sx, sy-6, rgbRef(15, 118, 110), 2)
			drawHomeLine(dc, sx, sy-6, sx+6, sy, rgbRef(15, 118, 110), 2)
			drawHomeLine(dc, sx+6, sy, sx, sy+6, rgbRef(15, 118, 110), 2)
			drawHomeLine(dc, sx, sy+6, sx-6, sy, rgbRef(15, 118, 110), 2)
		}
	}
}

func profileRestoreLocation(owner uintptr, p profileLocation) error {
	v, err := profileNativeViewport(owner, nil)
	if err != nil {
		return err
	}
	if p.DataID != profileDataID(v) || p.Domain != v.domain {
		return fmt.Errorf("书签资料或坐标域与当前剖面不同")
	}
	oldMode := compareMode
	if p.Mode != v.lineMode {
		if owner != compareHwnd || p.Mode < 0 || p.Mode > 1 || compareTD == nil {
			return fmt.Errorf("当前无法恢复书签的剖面方向")
		}
		profileRememberView()
		compareMode = p.Mode
	}
	line := p.Line
	v, err = profileNativeViewport(owner, &line)
	if err == nil {
		var plan profileSizePlan
		plan, err = profilePlanSize(v, profileSizeDraft{mode: d.SectionEndpoints, line: line, xUnit: 3, yUnit: 0, x: p.X, y: p.Y, changeX: true, changeY: true})
		if err == nil {
			// The bookmark stores native ranges, not a request to change
			// the user's current distance-vs-label display preference.
			plan.q.changeX = false
			err = profileApplySizePlan(plan, p.Mode == oldMode)
		}
	}
	if err != nil {
		if owner == compareHwnd {
			compareMode = oldMode
		}
		return err
	}
	if owner == compareHwnd && p.Mode != oldMode {
		pSendMessageW.Call(cc.mode, CB_SETCURSEL, uintptr(p.Mode), 0)
		configureCompareModeSlider()
	}
	profileSetPin(owner, p)
	return nil
}

func profileOpenPinAnalysis(owner uintptr, p profileLocation) error {
	if profilePinIdentity[owner] != profileSourceName(owner) {
		return fmt.Errorf("钉点所属资料已关闭")
	}
	var s traceAnalysisSelection
	if owner == compareHwnd && p.Geometry {
		a := tracePoststackAnchor{Owner: owner, SourceA: compareAPath, Mode: p.Mode, Role: "A", Trace: p.Trace, Inline: p.IL, Crossline: p.XL, Geometry: true, MarkerTimeUS: float64(p.TimeUS), HasMarkerTime: true}
		if q, ok := resolveTracePoststackAnchor(a); ok {
			s = q
		}
	}
	if len(s.Targets) == 0 {
		if f := profilePhysicalFiles(owner)[0]; f != nil {
			if c, err := profileTraceClock(f, p.Trace); err == nil {
				if i, ok := profileMarkerSample(c, p.TimeUS); ok {
					s.Targets = []traceAnalysisTarget{{Role: "A", Path: f.Info.Path, Trace: p.Trace, SampleStart: 0, SampleEnd: c.SampleCount - 1, MarkerSample: i}}
				}
			}
		}
	}
	if len(s.Targets) == 0 {
		return fmt.Errorf("钉点没有可用道")
	}
	traces := profilePinTraceIndices(owner, p)
	j := 0
	for _, t := range s.Targets {
		side := 0
		if t.Role == "B" {
			side = 1
		}
		if traces[side] != t.Trace {
			continue
		}
		if f := profilePhysicalFiles(owner)[side]; f != nil {
			if c, err := profileTraceClock(f, t.Trace); err == nil {
				if i, ok := profileMarkerSample(c, p.TimeUS); ok {
					t.MarkerSample = i
				}
			}
		}
		s.Targets[j] = t
		j++
	}
	s.Targets = s.Targets[:j]
	if j == 0 {
		return fmt.Errorf("钉点的真实道有歧义")
	}
	s.Difference = s.Difference && j == 2
	// An explicitly selected analysis scope is independent of display zoom.
	if traceAnalysisWindow.mode == traceAnalysisFollow && p.Y.Valid() {
		traceAnalysisWindow = traceAnalysisScope{mode: traceAnalysisManual, firstUS: int64(math.Round(p.Y.Min * 1000)), lastUS: int64(math.Round(p.Y.Max * 1000))}
	}
	showTraceAnalysisSelection(s)
	return nil
}

func profileCaptureDisplayTemplate(owner uintptr) (t profileDisplayTemplate, err error) {
	v, err := profileNativeViewport(owner, nil)
	if err != nil {
		return t, err
	}
	span := profileSizeDraft{mode: d.SectionSpan, xUnit: 2, yUnit: 0,
		changeX: true, changeY: true, y: d.Range{Max: v.y.View.Max - v.y.View.Min}}
	if v.ordinal != nil {
		if r, ok := displayDistanceRange(v.ordinal, v.x.View); ok {
			span.x.Max = math.Round(r.Max-r.Min) + 1
		}
	} else {
		span.changeX = false
	}
	if displayDistanceSettingsFor(owner).Enabled {
		if m, e := v.withDistance(); e == nil {
			if r, ok := displayDistanceRange(m.distance, v.x.View); ok {
				span.xUnit, span.x.Max = 0, r.Max-r.Min
			}
		}
	}
	if !v.y.View.Valid() {
		span.changeY = false
	}
	t.Size = profileSizeWire(span)
	if fixed := profileFixedScales[owner]; fixed != nil && fixed.path == v.file.Info.Path && fixed.mode == v.lineMode {
		p := profileSizeWire(fixed.q)
		t.Fixed = &p
	}
	t.Wave = poststackWaveDisplay
	if owner == compareHwnd {
		t.Mode, t.Opacity = profileCompareTemplateMode()
		t.LinkAB, t.LinkDelta = seismicCompareColorLinks()
		if profileCompareMode(t.Mode) == profileParallel && compareWorkspaceActive {
			t.Panels = 2
			if compareShowDiff {
				t.Panels = 3
			}
		}
	}
	for panel := range t.Colors {
		if owner == hwnd && panel > 0 {
			break
		}
		key := mainDisplayKey
		if owner == compareHwnd {
			key = seismicCompareKey(panel)
		}
		if s, ok := displayCommitted(owner, key); ok && s.Color != nil {
			c := s.Color.Clone()
			t.Colors[panel] = &c
			if o := displayOwners[owner]; o != nil && o.surfaces[key] != nil {
				t.Domains[panel] = o.surfaces[key].s.ColorDomain
			}
		}
	}
	return t, nil
}

func profileApplyDisplayTemplate(owner uintptr, t profileDisplayTemplate) error {
	v, err := profileNativeViewport(owner, nil)
	if err != nil {
		return err
	}
	q := t.Size.draft(v.line)
	if t.Fixed != nil {
		f := t.Fixed.draft(v.line)
		pw, ph, dpi := profilePlotSize(owner)
		// Combine fixed and span axes in one plan; independent axis rule is
		// preserved in the fixed-scale state for subsequent window changes.
		if f.changeX {
			q.changeX, q.xUnit, q.x.Max = true, f.xUnit, f.x.Max*float64(pw-1)*2.54/float64(max(dpi, 1))
			if q.xUnit == 2 {
				q.x.Max = math.Max(1, math.Round(q.x.Max)+1)
			}
		}
		if f.changeY {
			q.changeY, q.yUnit, q.y.Max = true, f.yUnit, f.y.Max*float64(ph-1)*2.54/float64(max(dpi, 1))
		}
	}
	plan, err := profilePlanSize(v, q)
	if err != nil {
		return err
	}
	for _, c := range t.Colors {
		if c != nil {
			if err := c.Valid(); err != nil {
				return err
			}
		}
	}
	if err = profileApplySizePlan(plan, true); err != nil {
		return err
	}
	profileCloseViewport(owner)
	if t.Fixed != nil {
		profileFixedScales[owner] = &profileFixedScale{path: v.file.Info.Path, mode: v.lineMode, q: t.Fixed.draft(v.line)}
	}
	for panel, c := range t.Colors {
		if c == nil || owner == hwnd && panel > 0 {
			continue
		}
		key := mainDisplayKey
		if owner == compareHwnd {
			key = seismicCompareKey(panel)
		}
		o := displayOwners[owner]
		if o == nil || o.surfaces[key] == nil {
			continue
		}
		e := o.surfaces[key]
		s, ok := displayCommittedForApply(owner, key), e.order != 0
		if !ok || s.Color == nil {
			continue
		}
		if (t.Domains[panel] == "agc-rms") != (e.s.ColorDomain == "agc-rms") {
			continue
		}
		col := c.Clone()
		s.Color = &col
		if err := displaySubmit(owner, key, e.s.Identity, s, t.LinkAB, t.LinkDelta); err != nil {
			return err
		}
	}
	if owner == compareHwnd {
		styleChanged := poststackWaveDisplay != t.Wave
		poststackApplyWaveDisplay(t.Wave.effective())
		profileCompareApplyTemplateMode(t.Mode, t.Opacity)
		if profileCompareMode(t.Mode) == profileParallel && (t.Panels == 2 || t.Panels == 3) {
			profileCompareSetThirdPane(owner, t.Panels == 3)
		}
		if styleChanged {
			renderCompareLine()
		}
	}
	return nil
}

func profileCloseReview(owner uintptr) {
	delete(profilePins, owner)
	delete(profilePinIdentity, owner)
	delete(profilePinStatusText, owner)
	delete(profilePinStatusVersion, owner)
}

// Return semantic popup actions, appended to the already existing plot
// menu. No additional permanently occupied toolbar space.
func profileWorkspaceMenu(owner uintptr, key string, x, y int, add func(int, string)) map[int]func() error {
	v, err := profileNativeViewport(owner, nil)
	if err != nil {
		return nil
	}
	actions := map[int]func() error{}
	item := func(id int, label string, fn func() error) { add(id, label); actions[id] = fn }
	item(20, "显示大小…", func() error {
		displayOpenEditor(owner, key, "", false)
		if o := displayOwners[owner]; o != nil && o.editor != nil {
			displayEditorCommand(o.editor, deProfileSize, 0)
		}
		return nil
	})
	item(21, "钉住此点", func() error {
		p, e := profilePick(owner, x, y)
		if e == nil {
			profileSetPin(owner, p)
		}
		return e
	})
	pin, hasPin := profilePins[owner]
	identity := profileDataID(v)
	if hasPin && pin.DataID == identity {
		item(22, "返回钉点", func() error { return profileRestoreLocation(owner, pin) })
		item(23, "钉点单道 / 频谱…", func() error { return profileOpenPinAnalysis(owner, pin) })
		item(26, "取消钉点", func() error {
			profileCloseReview(owner)
			if owner == compareHwnd {
				setText(cc.coordinates, "")
				invalidateCompareOverlayAll()
			}
			profileStatus(owner, "已取消钉点")
			return nil
		})
	}
	preferences := profileGetPrefs()
	item(24, "位置书签：保存此点与视窗", func() error {
		p, err := profilePick(owner, x, y)
		if err != nil {
			return err
		}
		preferences.Bookmarks = append([]profileLocation{p}, preferences.Bookmarks...)
		preferences.Bookmarks = preferences.Bookmarks[:min(12, len(preferences.Bookmarks))]
		return profileSavePrefs()
	})
	for i, mark := range preferences.Bookmarks {
		if mark.DataID != identity || mark.Domain != v.domain {
			continue
		}
		label := fmt.Sprintf("位置书签：%d · 道 %d · %g ms", i+1, mark.Trace+1, float64(mark.TimeUS)/1000)
		if mark.Geometry {
			label = fmt.Sprintf("位置书签：%d · IL %d / XL %d · %g ms", i+1, mark.IL, mark.XL, float64(mark.TimeUS)/1000)
		}
		item(40+i, label, func() error { return profileRestoreLocation(owner, mark) })
	}
	item(25, "显示模板：保存当前显示", func() error {
		t, err := profileCaptureDisplayTemplate(owner)
		if err != nil {
			return err
		}
		preferences.Templates = append([]profileDisplayTemplate{t}, preferences.Templates...)
		preferences.Templates = preferences.Templates[:min(4, len(preferences.Templates))]
		return profileSavePrefs()
	})
	for i, t := range preferences.Templates {
		item(70+i, fmt.Sprintf("显示模板：应用第 %d 项（最近在前）", i+1), func() error { return profileApplyDisplayTemplate(owner, t) })
	}
	return actions
}
