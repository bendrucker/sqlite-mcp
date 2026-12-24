package snapshot

import (
	"context"
	"encoding/binary"
	"fmt"
)

const (
	journalMagic      = "\xd9\xd5\x05\xf9\x20\xa1\x63\xd7"
	journalHeaderSize = 28
	// journalSector is the sector size SQLite assumes until it reads a header.
	journalSector = 512
	// lockByte is the offset of the page SQLite keeps free for its locks.
	lockByte = 1 << 30
)

// applyJournal undoes an unfinished transaction by writing the original pages
// that a rollback journal saved over a database image, following SQLite's
// own playback. See https://www.sqlite.org/fileformat2.html#the_rollback_journal.
func applyJournal(ctx context.Context, image, journal []byte, limit int64) ([]byte, error) {
	if namesSuperJournal(journal) {
		return nil, errSuperJournal
	}
	length := int64(len(journal))
	sector := int64(journalSector)
	var size, pages int64
	for off := int64(0); ; {
		off = (off + sector - 1) / sector * sector
		if off+max(sector, journalHeaderSize) > length {
			return image, nil
		}
		header := journal[off : off+journalHeaderSize]
		if string(header[:8]) != journalMagic {
			return image, nil
		}
		count := int64(binary.BigEndian.Uint32(header[8:]))
		nonce := binary.BigEndian.Uint32(header[12:])
		if off == 0 {
			pages = int64(binary.BigEndian.Uint32(header[16:]))
			sector = int64(binary.BigEndian.Uint32(header[20:]))
			size = int64(binary.BigEndian.Uint32(header[24:]))
			if size == 0 {
				size = int64(pageSize(image))
			}
			if !powerOfTwo(size, 512, 65536) || !powerOfTwo(sector, 32, 65536) {
				return image, nil
			}
			if pages*size > limit {
				return nil, fmt.Errorf("%d bytes is over the %d byte limit", pages*size, limit)
			}
			if count == 0xffffffff {
				count = (length - sector) / (size + 8)
			}
			if n := pages * size; int64(len(image)) < n {
				image = append(image, make([]byte, n-int64(len(image)))...)
			} else {
				image = image[:n]
			}
		}
		off += sector
		for range count {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if off+size+8 > length {
				return image, nil
			}
			record := journal[off : off+size+8]
			off += size + 8
			page, data := int64(binary.BigEndian.Uint32(record)), record[4:4+size]
			if page == 0 || page == lockByte/size+1 {
				return image, nil
			}
			if page > pages {
				continue
			}
			sum := nonce
			for i := size - 200; i > 0; i -= 200 {
				sum += uint32(data[i])
			}
			if sum != binary.BigEndian.Uint32(record[4+size:]) {
				return image, nil
			}
			copy(image[(page-1)*size:], data)
		}
	}
}

func powerOfTwo(n, low, high int64) bool {
	return n >= low && n <= high && n&(n-1) == 0
}

// namesSuperJournal reports whether the journal belongs to a transaction over
// several databases, which only the app can resolve.
func namesSuperJournal(journal []byte) bool {
	if len(journal) < 16 {
		return false
	}
	tail := journal[len(journal)-16:]
	return string(tail[8:]) == journalMagic && binary.BigEndian.Uint32(tail) != 0
}
