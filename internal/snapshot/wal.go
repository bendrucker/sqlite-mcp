package snapshot

import (
	"context"
	"encoding/binary"
	"fmt"
)

const (
	frameHeaderSize = 24
	// headerSize is the length of a database's own header.
	headerSize = 100
)

// pageSize reads the page size from a database header. It is 1, which is never
// valid, when there is none.
func pageSize(image []byte) int {
	if len(image) < headerSize {
		return 1
	}
	if n := int(binary.BigEndian.Uint16(image[16:])); n != 1 {
		return max(n, 1)
	}
	return 65536
}

// checksum continues SQLite's WAL checksum over b, whose length is a multiple of 8.
func checksum(order binary.ByteOrder, s [2]uint32, b []byte) [2]uint32 {
	for ; len(b) >= 8; b = b[8:] {
		s[0] += order.Uint32(b) + s[1]
		s[1] += order.Uint32(b[4:]) + s[0]
	}
	return s
}

// applyWAL writes the committed pages of a write-ahead log over a database
// image, following SQLite's recovery: frames count up to the last commit
// before the first frame whose salt or checksum is wrong, and a log with an
// invalid header is empty. See https://www.sqlite.org/fileformat2.html#the_write_ahead_log.
func applyWAL(ctx context.Context, image, wal []byte, limit int64) ([]byte, error) {
	if len(wal) < walHeaderSize {
		return image, nil
	}
	header := wal[:walHeaderSize]
	var order binary.ByteOrder
	switch binary.BigEndian.Uint32(header) {
	case 0x377f0682:
		order = binary.LittleEndian
	case 0x377f0683:
		order = binary.BigEndian
	default:
		return image, nil
	}
	size := int64(binary.BigEndian.Uint32(header[8:]))
	if size < 512 || size > 65536 || size&(size-1) != 0 {
		return image, nil
	}
	sum := checksum(order, [2]uint32{}, header[:24])
	if sum != stored(header[24:]) {
		return image, nil
	}
	if v := binary.BigEndian.Uint32(header[4:]); v != 3007000 {
		return nil, fmt.Errorf("write-ahead log has unknown version %d", v)
	}

	committed, pending := map[uint32]int64{}, map[uint32]int64{}
	var pages int64
	frameSize := frameHeaderSize + size
	for off := int64(walHeaderSize); off+frameSize <= int64(len(wal)); off += frameSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		frame := wal[off : off+frameSize]
		page := binary.BigEndian.Uint32(frame)
		if page == 0 || string(frame[8:16]) != string(header[16:24]) {
			break
		}
		sum = checksum(order, checksum(order, sum, frame[:8]), frame[frameHeaderSize:])
		if sum != stored(frame[16:]) {
			break
		}
		pending[page] = off + frameHeaderSize
		if n := binary.BigEndian.Uint32(frame[4:]); n != 0 {
			pages = int64(n)
			for p, at := range pending {
				committed[p] = at
			}
			clear(pending)
		}
	}
	if pages == 0 {
		return image, nil
	}

	total := pages * size
	if total > limit {
		return nil, fmt.Errorf("%d bytes is over the %d byte limit", total, limit)
	}
	if int64(len(image)) < total {
		image = append(image, make([]byte, total-int64(len(image)))...)
	}
	image = image[:total]
	for p, at := range committed {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if int64(p) > pages {
			continue
		}
		copy(image[(int64(p)-1)*size:], wal[at:at+size])
	}
	return image, nil
}

func stored(b []byte) [2]uint32 {
	return [2]uint32{binary.BigEndian.Uint32(b), binary.BigEndian.Uint32(b[4:])}
}
