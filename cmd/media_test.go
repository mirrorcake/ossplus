package main

import (
	"encoding/csv"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mirrorcake/ossplus"
)

func TestGetM3U8Loads(t *testing.T) {
	src := ossplus.OSSPair{
		Bucket: "example-bucket",
		Obj:    "video/playlist.m3u8",
		Local:  "testdata/playlist.m3u8",
	}
	dir := t.TempDir()
	pl, loads, err := GetM3U8Loads(src, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := ossplus.Loads{
		Direction: ossplus.Downloads,
		Data: []ossplus.OSSPair{
			{Bucket: src.Bucket, Obj: "video/seg-01.ts", Local: filepath.Join(dir, "video_seg-01.ts")},
			{Bucket: "example-cdn", Obj: "video/seg-02.ts", Local: filepath.Join(dir, "video_seg-02.ts")},
		},
	}
	if !reflect.DeepEqual(loads, want) {
		t.Fatalf("loads = %+v, want %+v", loads, want)
	}
	if pl.Len() != len(want.Data) {
		t.Fatalf("playlist length = %d, want %d", pl.Len(), len(want.Data))
	}
	entry := pl.Front()
	for _, pair := range want.Data {
		if entry.URI != pair.Local {
			t.Errorf("segment URI = %q, want %q", entry.URI, pair.Local)
		}
		entry = entry.Next()
	}
}

func TestGetMP4Loads(t *testing.T) {
	dir := t.TempDir()
	src := ossplus.OSSPair{Bucket: "example-bucket", Obj: "video/segments.csv"}
	const input = "part-00.mp4,0.000000,1.250000\n\"clips/a,b's part.mp4\",1.250000,2.500000\n"
	want := ossplus.Loads{
		Direction: ossplus.Downloads,
		Data: []ossplus.OSSPair{
			{Bucket: src.Bucket, Obj: "video/part-00.mp4", Local: filepath.Join(dir, "video_part-00.mp4")},
			{Bucket: src.Bucket, Obj: "clips/a,b's part.mp4", Local: filepath.Join(dir, "clips_a,b's part.mp4")},
		},
	}
	for _, concat := range []bool{false, true} {
		list, loads, err := GetMP4Loads(strings.NewReader(input), src, dir, concat)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loads, want) {
			t.Fatalf("loads = %+v, want %+v", loads, want)
		}
		if concat {
			expected := "ffconcat version 1.0\nfile '" + dir + "/video_part-00.mp4'\nfile '" + dir + "/clips_a,b'\\''s part.mp4'\n"
			if list != expected {
				t.Errorf("concat = %q, want %q", list, expected)
			}
			continue
		}
		rows, err := csv.NewReader(strings.NewReader(list)).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		expected := [][]string{
			{want.Data[0].Local, "0.000000", "1.250000"},
			{want.Data[1].Local, "1.250000", "2.500000"},
		}
		if !reflect.DeepEqual(rows, expected) {
			t.Errorf("csv = %q, want %q", rows, expected)
		}
	}
}

func TestRejectInvalidSegmentCSV(t *testing.T) {
	dir := t.TempDir()
	for _, input := range []string{"", "one.mp4", ",0,1", "a.mp4,0,1,2", "file,start,end", "a.mp4,2,1", "a.mp4,0,NaN", "a/b.mp4,0,1\na_b.mp4,1,2"} {
		if _, _, err := GetMP4Loads(strings.NewReader(input), ossplus.OSSPair{}, dir, false); err == nil {
			t.Errorf("accepted invalid segment list %q", input)
		}
	}
}
