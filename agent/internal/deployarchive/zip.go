package deployarchive

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
)

// checkZipDirectory bounds metadata allocations before archive/zip loads the
// directory. Accept single-disk ZIP32 archives with a contiguous directory.
func checkZipDirectory(ctx context.Context, input *io.SectionReader, entryLimit int) error {
	const endSize = 22
	const headerSize = 46
	const maxDirectoryBytes = 16 << 20
	tail := make([]byte, min(input.Size(), endSize+65535))
	tailOffset := input.Size() - int64(len(tail))
	if _, err := input.ReadAt(tail, tailOffset); err != nil {
		return ErrInvalid
	}
	for i := len(tail) - endSize; i >= 0; i-- {
		end := tail[i:]
		if !bytes.HasPrefix(end, []byte("PK\x05\x06")) {
			continue
		}
		length := int(binary.LittleEndian.Uint16(end[20:22]))
		if length > len(end)-endSize {
			continue
		}
		count := int(binary.LittleEndian.Uint16(end[10:12]))
		size := int64(binary.LittleEndian.Uint32(end[12:16]))
		offset := int64(binary.LittleEndian.Uint32(end[16:20]))
		if length != len(end)-endSize || binary.LittleEndian.Uint32(end[4:8]) != 0 ||
			count != int(binary.LittleEndian.Uint16(end[8:10])) || count == 65535 ||
			offset+size != tailOffset+int64(i) {
			return ErrInvalid
		}
		if count > entryLimit || size > maxDirectoryBytes {
			return ErrLimit
		}
		var header [headerSize]byte
		for range count {
			if err := ctx.Err(); err != nil {
				return err
			}
			if size < headerSize {
				return ErrInvalid
			}
			if _, err := input.ReadAt(header[:], offset); err != nil || !bytes.HasPrefix(header[:], []byte("PK\x01\x02")) {
				return ErrInvalid
			}
			length := int64(headerSize) + int64(binary.LittleEndian.Uint16(header[28:30])) +
				int64(binary.LittleEndian.Uint16(header[30:32])) + int64(binary.LittleEndian.Uint16(header[32:34]))
			offset += length
			size -= length
		}
		if size != 0 {
			return ErrInvalid
		}
		return nil
	}
	return ErrInvalid
}
