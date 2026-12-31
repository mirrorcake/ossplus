package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/practigo/m3u8"

	"github.com/mirrorcake/ossplus"
)

type IdxRange struct {
	Start int
	End   int
}

// RangeFromStr ...
func RangeFromStr(s string) *IdxRange {
	if s == "" {
		return &IdxRange{0, -1}
	}
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return &IdxRange{-1, -1}
	}
	start, e1 := strconv.Atoi(parts[0])
	end, e2 := strconv.Atoi(parts[1])
	if e1 != nil || e2 != nil {
		return &IdxRange{-1, -1}
	}
	return &IdxRange{start, end}
}

// resolveSegment handles OSS URLs and references relative to the playlist.
func resolveSegment(src ossplus.OSSPair, uri string) (bucket, obj string, err error) {
	if strings.Contains(uri, "://") {
		tri, e := ossplus.ParseOSSURL(uri, ossplus.LoadTypeM3U8)
		return tri.Bucket, tri.Object, e
	}
	resolved, e := m3u8.ResolveURL(src.Obj, uri)
	if e != nil {
		return "", "", e
	}
	u, e := url.Parse(resolved)
	if e != nil {
		return "", "", e
	}
	return src.Bucket, strings.TrimPrefix(u.Path, "/"), nil
}

// GetM3U8Loads gets the OSS loads for downloading a M3U8 file
// specified by src and its segments  to dir.
func GetM3U8Loads(src ossplus.OSSPair, dir string, roi *IdxRange) (abs *m3u8.Playlist, l ossplus.Loads, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return
	}

	f, err := os.Open(src.Local)
	if err != nil {
		return
	}

	defer f.Close()
	abs, err = m3u8.DecodeStrict(f, false)
	if err != nil {
		err = fmt.Errorf("decode m3u8: %w", err)
		return
	}

	l.Direction = ossplus.Downloads
	l.Data = make([]ossplus.OSSPair, 0)
	handled := make(map[string]string)
	localKeys := make(map[string]string)
	getPair := func(uri string) (string, error) {
		bucket, obj, e := resolveSegment(src, uri)
		if e != nil {
			return "", e
		}
		if obj == "" || obj == "." || obj == ".." || strings.ContainsAny(obj, "\r\n\x00") {
			return "", errors.New("invalid segment object")
		}
		key := bucket + "/" + obj
		if local, ok := handled[key]; ok {
			return local, nil
		}
		local := filepath.Join(dir, strings.ReplaceAll(obj, "/", "_"))
		if previous, ok := localKeys[local]; ok && previous != key {
			return "", fmt.Errorf("segments %q and %q collide locally", previous, key)
		}
		localKeys[local] = key
		handled[key] = local
		l.Data = append(l.Data, ossplus.OSSPair{Bucket: bucket, Obj: obj, Local: local})
		return local, nil
	}
	n := abs.Len()
	if n == 0 {
		return nil, l, errors.New("empty playlist")
	}
	from, to := 0, n-1
	if roi != nil {
		from = roi.Start
		to = roi.End
		if to < 0 {
			to = n + to
		}
		if from < 0 || from >= n || to < from || to >= n {
			return nil, l, errors.New("segment range outside playlist")
		}
	}
	originalSequence := abs.SeqNo
	var activeMap *m3u8.XMapAttr
	var remove []*m3u8.Entry
	i := 0
	for e := abs.Front(); e != nil; e = e.Next() {
		if e.XMap != nil {
			activeMap = e.XMap
		}
		if i >= from && i <= to {
			if i == from && e.XMap == nil && activeMap != nil {
				copied := *activeMap
				e.XMap = &copied
			}
			if e.XMap != nil {
				local, eErr := getPair(e.XMap.URI)
				if eErr != nil {
					return nil, l, eErr
				}
				e.XMap.URI = local
			}
			local, eErr := getPair(e.URI)
			if eErr != nil {
				return nil, l, eErr
			}
			e.URI = local
		} else {
			remove = append(remove, e)
		}
		i++
	}
	for _, e := range remove {
		abs.Remove(e)
	}
	abs.SeqNo = originalSequence + from

	return
}

// GetMP4Loads rewrites an FFmpeg segment CSV as a local CSV or ffconcat list.
func GetMP4Loads(r io.Reader, src ossplus.OSSPair, dir string, toConcat bool) (string, ossplus.Loads, error) {
	var loads ossplus.Loads
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", loads, err
	}
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = 3
	var list strings.Builder
	writer := csv.NewWriter(&list)
	if toConcat {
		list.WriteString("ffconcat version 1.0\n")
	}
	loads.Direction = ossplus.Downloads
	seen := make(map[string]string)
	for i := 1; ; i++ {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", loads, fmt.Errorf("segment CSV: %w", err)
		}
		start, errStart := strconv.ParseFloat(row[1], 64)
		end, errEnd := strconv.ParseFloat(row[2], 64)
		if errStart != nil || errEnd != nil || math.IsNaN(start) || math.IsNaN(end) ||
			math.IsInf(start, 0) || math.IsInf(end, 0) || end < start {
			return "", loads, fmt.Errorf("invalid segment times in record %d", i)
		}

		// FFmpeg emits basenames by default. Preserve explicit OSS key prefixes.
		obj := row[0]
		if obj == "" || obj == "." || obj == ".." || strings.ContainsAny(obj, "\r\n\x00") {
			return "", loads, fmt.Errorf("invalid segment filename in record %d", i)
		}
		if !strings.Contains(obj, "/") {
			obj = path.Join(path.Dir(src.Obj), obj)
		}
		local := filepath.Join(dir, strings.ReplaceAll(obj, "/", "_"))
		if prev, ok := seen[local]; !ok {
			seen[local] = obj
			loads.Data = append(loads.Data, ossplus.OSSPair{Bucket: src.Bucket, Obj: obj, Local: local})
		} else if prev != obj {
			return "", loads, fmt.Errorf("segments %q and %q map to the same local file", prev, obj)
		}
		if toConcat {
			fmt.Fprintf(&list, "file '%s'\n", strings.ReplaceAll(local, "'", "'\\''"))
		} else {
			row[0] = local
			if err := writer.Write(row); err != nil {
				return "", loads, err
			}
		}
	}
	if len(loads.Data) == 0 {
		return "", loads, errors.New("empty segment CSV")
	}
	writer.Flush()
	return list.String(), loads, writer.Error()
}
