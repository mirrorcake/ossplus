package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/practigo/m3u8"

	"github.com/mirrorcake/ossplus"
)

func SignM3U8(l ossplus.Loader, src ossplus.OSSPair, seg2sign int, expireSeconds int64) (abs *m3u8.Playlist, err error) {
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

	handled := make(map[string]string) // to handle byte-range m3u8 repeatly download same file

	sign := func(uri string) (string, error) {
		if cached, ok := handled[uri]; ok {
			return cached, nil
		}
		bucket, obj, e := resolveSegment(src, uri)
		if e != nil {
			return "", e
		}
		signed, e := l.Sign(context.TODO(), bucket, obj, expireSeconds)
		if e == nil {
			handled[uri] = signed
		}
		return signed, e
	}

	var (
		uri string
		i   = 1
	)
	for e := abs.Front(); e != nil; e = e.Next() {
		if seg2sign > 0 && i > seg2sign {
			break
		}
		i++

		uri, err = sign(e.URI)
		if err != nil {
			err = fmt.Errorf("sign uri %s: %w", e.URI, err)
			return
		}

		e.URI = uri
		if e.XMap != nil {
			uri, err = sign(e.XMap.URI)
			if err != nil {
				return
			}
			e.XMap.URI = uri
		}
	}

	if abs.Front() == nil {
		err = errors.New("no entry for playlist")
	}
	return
}
