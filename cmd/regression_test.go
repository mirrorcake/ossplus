package main

import (
	"context"
	"fmt"
	"github.com/mirrorcake/ossplus"
	"os"
	"path/filepath"
	"testing"
)

type stub struct {
	ossplus.Loader
	calls []string
	index string
	fail  bool
}

func (s *stub) Sign(ctx context.Context, bucket, obj string, exp int64) (string, error) {
	s.calls = append(s.calls, bucket+" | "+obj)
	return "http://example.invalid/signed.ts", nil
}
func (s *stub) Load(ctx context.Context, v ossplus.Loads) error {
	for _, p := range v.Data {
		data := "test-media"
		if p.Obj == "index.m3u8" || p.Obj == "index.csv" {
			data = s.index
		} else if s.fail {
			return fmt.Errorf("test failure")
		}
		if err := os.WriteFile(p.Local, []byte(data), 0600); err != nil {
			return err
		}
	}
	return nil
}
func TestPlaylistSequenceAndRanges(t *testing.T) {
	for _, seq := range []int{0, 1, 123} {
		d := t.TempDir()
		src := ossplus.OSSPair{Bucket: "example-bucket", Obj: "index.m3u8", Local: filepath.Join(d, "i")}
		v := fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:6.0,\na.ts\n#EXTINF:6.0,\nb.ts\n#EXT-X-ENDLIST\n", seq)
		os.WriteFile(src.Local, []byte(v), 0600)
		for _, roi := range []*IdxRange{nil, RangeFromStr(""), RangeFromStr("1:1")} {
			pl, loads, err := GetM3U8Loads(src, d, roi)
			if err != nil {
				t.Fatal(err)
			}
			want, from := 2, 0
			if roi != nil && roi.Start == 1 {
				want, from = 1, 1
			}
			if pl.SeqNo != seq+from || len(loads.Data) != want {
				t.Fatal("wrong sequence/range")
			}
		}
		for _, r := range []string{"12:15", "junk", "1:0", "-1:1", "1:no"} {
			if _, _, err := GetM3U8Loads(src, d, RangeFromStr(r)); err == nil {
				t.Fatal("accepted range", r)
			}
		}
	}
}
func TestSignAbsoluteSegment(t *testing.T) {
	s := &stub{}
	_, err := SignM3U8(s, ossplus.OSSPair{Bucket: "example-bucket", Obj: "video/playlist.m3u8", Local: "testdata/playlist.m3u8"}, -1, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 2 || s.calls[1] != "example-cdn | video/seg-02.ts" {
		t.Fatal(s.calls)
	}
}
func TestMediaOutputPreserved(t *testing.T) {
	d := t.TempDir()
	out := filepath.Join(d, "out")
	os.WriteFile(out, []byte("old"), 0600)
	s := &stub{index: "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\na.ts\n#EXT-X-ENDLIST\n", fail: true}
	p := payloads{Value: ossplus.Loads{Data: []ossplus.OSSPair{{Bucket: "example-bucket", Obj: "index.m3u8", Local: out}}}}
	if err := downloadM3U8(s, p); err == nil {
		t.Fatal("expected failed segment")
	}
	b, _ := os.ReadFile(out)
	if string(b) != "old" {
		t.Fatal("old output lost")
	}
	if err := downloadM3U8(s, payloads{}); err == nil {
		t.Fatal("empty payload accepted")
	}
	s.index = "clip.mp4,0,1\n"
	s.fail = false
	p.Value.Data[0].Obj = "index.csv"
	p.Value.Data[0].Local = filepath.Join(d, "clip.mp4")
	if err := downloadMP4CSV(s, p, true); err == nil {
		t.Fatal("output collision accepted")
	}
}

func TestCMAFRangeAndCollision(t *testing.T) {
	dir := t.TempDir()
	src := ossplus.OSSPair{Bucket: "example-bucket", Obj: "video/index.m3u8", Local: filepath.Join(dir, "input")}
	text := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:42\n#EXT-X-MAP:URI=\"init.bin\"\n#EXTINF:6.0,\na.m4s\n#EXTINF:6.0,\nb.m4s\n#EXT-X-ENDLIST\n"
	os.WriteFile(src.Local, []byte(text), 0600)
	pl, loads, err := GetM3U8Loads(src, dir, RangeFromStr("1:1"))
	if err != nil || pl.SeqNo != 43 || pl.Front().XMap == nil || len(loads.Data) != 2 {
		t.Fatal("CMAF map/range", err)
	}
	text = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\na/b.ts\n#EXTINF:6.0,\na_b.ts\n#EXT-X-ENDLIST\n"
	os.WriteFile(src.Local, []byte(text), 0600)
	if _, _, err := GetM3U8Loads(src, dir, nil); err == nil {
		t.Fatal("segment collision accepted")
	}
}
