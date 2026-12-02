package seoimage

import (
	"bytes"
	"encoding/binary"
)

func rasterOrientation(raw []byte, format string) (int, error) {
	var exif []byte
	var err error
	if format == "jpeg" {
		exif, err = jpegOrientationMetadata(raw)
	} else {
		exif, err = chunkOrientationMetadata(raw, format == "webp")
	}
	if err != nil {
		return 0, err
	}
	if exif == nil {
		return 1, nil
	}
	return tiffOrientation(bytes.TrimPrefix(exif, []byte("Exif\x00\x00")))
}

func jpegOrientationMetadata(raw []byte) ([]byte, error) {
	var exif []byte
	for i := 2; i < len(raw); {
		if raw[i] != 0xff {
			return nil, ErrImageFormat
		}
		for i < len(raw) && raw[i] == 0xff {
			i++
		}
		if i == len(raw) {
			return nil, ErrImageFormat
		}
		marker := raw[i]
		i++
		if marker == 0xda || marker == 0xd9 {
			break
		}
		if marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			continue
		}
		if len(raw)-i < 2 {
			return nil, ErrImageFormat
		}
		size := int(binary.BigEndian.Uint16(raw[i : i+2]))
		if size < 2 || size > len(raw)-i {
			return nil, ErrImageFormat
		}
		data := raw[i+2 : i+size]
		if marker == 0xe1 && bytes.HasPrefix(data, []byte("Exif\x00\x00")) {
			if exif != nil {
				return nil, ErrImageFormat
			}
			exif = data
		}
		i += size
	}
	return exif, nil
}

func chunkOrientationMetadata(raw []byte, riff bool) ([]byte, error) {
	start, header, suffix := 8, 8, 4
	if riff {
		start, suffix = 12, 0
		if len(raw) < start || int64(binary.LittleEndian.Uint32(raw[4:8]))+8 != int64(len(raw)) {
			return nil, ErrImageFormat
		}
	}
	var exif []byte
	for i := start; i < len(raw); {
		if len(raw)-i < header+suffix {
			return nil, ErrImageFormat
		}
		var kind string
		var size uint32
		if riff {
			kind, size = string(raw[i:i+4]), binary.LittleEndian.Uint32(raw[i+4:i+8])
		} else {
			kind, size = string(raw[i+4:i+8]), binary.BigEndian.Uint32(raw[i:i+4])
		}
		if uint64(size) > uint64(len(raw)-i-header-suffix) {
			return nil, ErrImageFormat
		}
		end := i + header + int(size)
		data := raw[i+header : end]
		switch kind {
		case "acTL", "ANIM", "ANMF":
			return nil, ErrImageFormat
		case "EXIF", "eXIf":
			if exif != nil {
				return nil, ErrImageFormat
			}
			exif = data
		}
		i = end + suffix
		if riff && size%2 != 0 {
			i++
		}
		if i > len(raw) {
			return nil, ErrImageFormat
		}
	}
	return exif, nil
}

func tiffOrientation(data []byte) (int, error) {
	if len(data) < 8 {
		return 0, ErrImageFormat
	}
	var byteOrder binary.ByteOrder
	switch string(data[:2]) {
	case "II":
		byteOrder = binary.LittleEndian
	case "MM":
		byteOrder = binary.BigEndian
	default:
		return 0, ErrImageFormat
	}
	offset := uint64(byteOrder.Uint32(data[4:8]))
	if byteOrder.Uint16(data[2:4]) != 42 || offset < 8 || offset+2 > uint64(len(data)) {
		return 0, ErrImageFormat
	}
	entries := int(byteOrder.Uint16(data[offset : offset+2]))
	if offset+2+uint64(entries)*12+4 > uint64(len(data)) {
		return 0, ErrImageFormat
	}
	orientation := 1
	found := false
	for i := range entries {
		start := int(offset) + 2 + i*12
		entry := data[start : start+12]
		if byteOrder.Uint16(entry[:2]) != 0x0112 {
			continue
		}
		orientation = int(byteOrder.Uint16(entry[8:10]))
		if found || byteOrder.Uint16(entry[2:4]) != 3 || byteOrder.Uint32(entry[4:8]) != 1 ||
			orientation < 1 || orientation > 8 {
			return 0, ErrImageFormat
		}
		found = true
	}
	return orientation, nil
}
