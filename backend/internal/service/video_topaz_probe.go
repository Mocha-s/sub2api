package service

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
)

type topazSource struct {
	width, height int
	fps, seconds  float64
}

func readTopazSource(r io.Reader) (topazSource, error) {
	var source topazSource
	moov, err := readMP4Moov(io.LimitReader(r, videoReferenceMaxBytes))
	if err != nil {
		return source, err
	}
	movie, _, err := mp4Child(moov, "mvhd")
	if err != nil {
		return source, err
	}
	scale, duration, err := mp4Timing(movie)
	if err != nil {
		return source, err
	}
	source.seconds = float64(duration) / float64(scale)
	if source.seconds > videoTaskMaxSeconds {
		return source, errors.New("invalid movie duration")
	}
	for {
		track, rest, err := mp4Child(moov, "trak")
		if err == io.EOF && source.width > 0 {
			return source, nil
		}
		if err != nil {
			return source, err
		}
		moov = rest
		media, _, err := mp4Child(track, "mdia")
		if err != nil {
			return source, err
		}
		handler, _, err := mp4Child(media, "hdlr")
		if err != nil || len(handler) < 12 {
			return source, errors.New("missing track type")
		}
		if string(handler[8:12]) != "vide" {
			continue
		}
		if source.width != 0 {
			return source, errors.New("multiple video tracks")
		}
		header, _, err := mp4Child(track, "tkhd")
		if err != nil || len(header) < 84 || header[0] > 1 {
			return source, errors.New("invalid video track header")
		}
		offset := 76 + 12*int(header[0])
		if len(header) < offset+8 {
			return source, io.ErrUnexpectedEOF
		}
		// tkhd includes edits and uses the movie timescale, unlike the raw media duration.
		trackDuration := uint64(binary.BigEndian.Uint32(header[20:]))
		if header[0] == 1 {
			trackDuration = binary.BigEndian.Uint64(header[28:])
		}
		if trackDuration == 0 || trackDuration > duration+1 {
			return source, errors.New("inconsistent video track duration")
		}
		// tkhd stores display dimensions as unsigned 16.16 fixed point.
		width, height := binary.BigEndian.Uint32(header[offset:]), binary.BigEndian.Uint32(header[offset+4:])
		if width == 0 || height == 0 || (width|height)&0xffff != 0 {
			return source, errors.New("invalid video dimensions")
		}
		source.width, source.height = int(width>>16), int(height>>16)
		source.fps, err = topazSourceFPS(media)
		if err != nil {
			return source, err
		}
	}
}

func topazSourceFPS(media []byte) (float64, error) {
	header, _, err := mp4Child(media, "mdhd")
	if err != nil {
		return 0, err
	}
	scale, duration, err := mp4Timing(header)
	if err != nil {
		return 0, err
	}
	table := media
	for _, kind := range []string{"minf", "stbl", "stts"} {
		table, _, err = mp4Child(table, kind)
		if err != nil {
			return 0, err
		}
	}
	if len(table) < 8 || table[0] != 0 || uint64(binary.BigEndian.Uint32(table[4:]))*8 != uint64(len(table)-8) {
		return 0, errors.New("invalid video timing table")
	}
	// Sum runs without expanding individual samples or rounding fractional rates.
	var frames, ticks uint64
	for table = table[8:]; len(table) > 0; table = table[8:] {
		count, delta := uint64(binary.BigEndian.Uint32(table)), uint64(binary.BigEndian.Uint32(table[4:]))
		if count == 0 || delta == 0 || frames+count > math.MaxUint32 || count*delta > duration-ticks {
			return 0, errors.New("invalid frame timing")
		}
		frames += count
		ticks += count * delta
	}
	if ticks != duration {
		return 0, errors.New("inconsistent video duration")
	}
	return float64(frames) * float64(scale) / float64(ticks), nil
}
