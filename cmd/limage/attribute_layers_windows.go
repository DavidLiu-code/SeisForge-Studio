//go:build windows

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Accept the column names in the horizon workspace's text export and its
// explicit-unit sample CSV. Never infer the unit or interpolate absent picks.
func attributeImportLayers(ctx context.Context, path, dataset string) ([]*attributeLayer, error) {
	if dataset == "" {
		return nil, fmt.Errorf("请选择要绑定的地震资料")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return nil, fmt.Errorf("请使用不超过 64 MiB 的普通 CSV／TSV 层位文件")
	}
	return attributeReadLayers(ctx, io.LimitReader(f, (64<<20)+1), strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), dataset)
}

func attributeReadLayers(ctx context.Context, from io.Reader, fallback, dataset string) ([]*attributeLayer, error) {
	hash := sha256.New()
	buf := bufio.NewReaderSize(io.TeeReader(from, hash), 32<<10)
	first, err := buf.ReadSlice('\n')
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("无法读取层位表头：%w", err)
	}
	line := strings.TrimPrefix(string(first), "\ufeff")
	reader := csv.NewReader(io.MultiReader(strings.NewReader(line), buf))
	if strings.Count(line, "\t") > strings.Count(line, ",") {
		reader.Comma = '\t'
	} else if strings.Count(line, ";") > strings.Count(line, ",") {
		reader.Comma = ';'
	}
	// With a tab delimiter, encoding/csv's leading whitespace rule otherwise
	// swallows blank IL/XL columns before a legacy physical-trace coordinate.
	reader.TrimLeadingSpace = reader.Comma != '\t'
	head, err := reader.Read()
	if err != nil {
		return nil, fmt.Errorf("缺少有效的层位表头：%w", err)
	}
	columns := make(map[string]int, len(head))
	for i, h := range head {
		h = strings.ToLower(strings.TrimSpace(h))
		if _, exists := columns[h]; h != "" && exists {
			return nil, fmt.Errorf("层位表头重复：%s", h)
		}
		columns[h] = i
	}
	col := func(names ...string) int {
		for _, name := range names {
			if i, ok := columns[name]; ok {
				return i
			}
		}
		return -1
	}
	il, xl, trace := col("inline", "il"), col("crossline", "xline", "xl"), col("physical_trace", "trace")
	name, domain, unit := col("layer", "horizon", "name"), col("domain"), col("unit")
	missing, unmatched := col("missing"), col("unmatched")
	value, fixedUnit := col("time_ms"), "ms"
	if value < 0 {
		value, fixedUnit = col("time_s", "time_seconds"), "s"
	}
	if value < 0 {
		value, fixedUnit = col("time_us"), "us"
	}
	if value < 0 {
		value, fixedUnit = col("value", "time"), ""
	}
	if (il < 0 || xl < 0) && trace < 0 || value < 0 || fixedUnit == "" && unit < 0 {
		return nil, fmt.Errorf("需要 inline,crossline 或 physical_trace，以及 time_ms／time_s／time_us 或 value,unit 列")
	}
	get := func(row []string, i int) string {
		if i >= 0 {
			return strings.TrimSpace(row[i])
		}
		return ""
	}
	marked := func(value string) bool {
		return strings.EqualFold(value, "true") || strings.EqualFold(value, "yes") || value == "1"
	}
	byName := make(map[string]*attributeLayer)
	var layers []*attributeLayer
	points := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取层位表失败：%w", err)
		}
		ln, _ := reader.FieldPos(0)
		v := get(row, value)
		switch strings.ToLower(v) {
		case "", "na", "n/a", "nan", "null", "-":
			continue
		}
		if marked(get(row, missing)) || marked(get(row, unmatched)) {
			continue
		}
		if d := strings.ToLower(get(row, domain)); d != "" && d != "time" && d != "时间" {
			return nil, fmt.Errorf("第 %d 行不是时间域层位；没有时深转换时不能混用", ln)
		}
		u := strings.ToLower(get(row, unit))
		if fixedUnit != "" {
			if u != "" && u != fixedUnit {
				return nil, fmt.Errorf("第 %d 行单位 %q 与表头 %s 不一致", ln, u, fixedUnit)
			}
			u = fixedUnit
		}
		n, err := strconv.ParseFloat(v, 64)
		switch u {
		case "ms":
			n *= 1000
		case "s":
			n *= 1e6
		case "us", "µs", "μs":
		default:
			return nil, fmt.Errorf("第 %d 行单位无效：只接受 ms、s 或 us", ln)
		}
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, fmt.Errorf("第 %d 行时间无效：%q", ln, v)
		}
		label := get(row, name)
		if label == "" {
			label = fallback
		}
		layer := byName[label]
		if layer == nil {
			if len(layers) >= 128 {
				return nil, fmt.Errorf("文件中的层位超过 128 个")
			}
			layer = &attributeLayer{Name: label, Dataset: dataset, TimesUS: make(map[attributeLocation]float64), TraceTimesUS: make(map[int64]float64)}
			byName[label] = layer
			layers = append(layers, layer)
		}
		a, b := get(row, il), get(row, xl)
		switch {
		case a != "" || b != "":
			i, e1 := strconv.ParseInt(a, 10, 32)
			j, e2 := strconv.ParseInt(b, 10, 32)
			if e1 != nil || e2 != nil {
				return nil, fmt.Errorf("第 %d 行 Inline/Crossline 必须均为有效整数", ln)
			}
			k := attributeLocation{IL: int32(i), XL: int32(j)}
			if old, ok := layer.TimesUS[k]; ok && old != n {
				return nil, fmt.Errorf("第 %d 行层位 %s 在 IL %d／XL %d 有冲突值", ln, label, i, j)
			}
			layer.TimesUS[k] = n
		default:
			id, e := strconv.ParseInt(get(row, trace), 10, 64)
			if e != nil || id <= 0 {
				return nil, fmt.Errorf("第 %d 行物理道号必须从 1 起算", ln)
			}
			if old, ok := layer.TraceTimesUS[id-1]; ok && old != n {
				return nil, fmt.Errorf("第 %d 行层位 %s 的物理道 %d 有冲突值", ln, label, id)
			}
			layer.TraceTimesUS[id-1] = n
		}
		points++
		if points > 1_000_000 {
			return nil, fmt.Errorf("层位文件超过 100 万条记录，请先分区")
		}
	}
	if len(layers) == 0 {
		return nil, fmt.Errorf("没有有效层位点")
	}
	for _, layer := range layers {
		layer.Version = fmt.Sprintf("%x", hash.Sum(nil)) + ":" + layer.Name
	}
	return layers, nil
}
