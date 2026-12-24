package snapshot

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"regexp"
)

const (
	journalMagic      = "\xd9\xd5\x05\xf9\x20\xa1\x63\xd7"
	journalHeaderSize = 28
	// journalSector is the sector size SQLite assumes until it reads a header.
	journalSector = 512
	// lockByte is the offset of the page SQLite keeps free for its locks.
	lockByte = 1 << 30
	// maxPath is the longest super-journal name SQLite reads.
	maxPath = 512
)

// applyJournal undoes an unfinished transaction by writing the original pages
// that a rollback journal saved over a database image, following SQLite's
// own playback. See https://www.sqlite.org/fileformat2.html#the_rollback_journal.
func applyJournal(ctx context.Context, image, journal []byte, limit int64) ([]byte, error) {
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

// committed reports whether the journal belongs to a transaction over several
// databases that has already committed. Such a journal names a super-journal
// at its end, and deleting the super-journal is what commits, so once that file
// is gone the journal must not be played back.
func committed(journal []byte) (bool, error) {
	name := superJournal(journal)
	if name == "" {
		return false, nil
	}
	fi, err := os.Stat(name)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return fi.Mode().IsRegular() && fi.Size() == 0, nil
}

// superName is the ending SQLite gives every super-journal.
var superName = regexp.MustCompile(`-mj[0-9A-Fa-f]{6}9[0-9A-Fa-f]{2}$`)

// superJournal returns the super-journal a journal names, or "" if there is
// none or the name is damaged, in which case SQLite plays the journal back.
func superJournal(journal []byte) string {
	n := int64(len(journal))
	// A journal with a zeroed header is a finished one that the app kept.
	if n < 16 || journal[0] == 0 || string(journal[n-8:]) != journalMagic {
		return ""
	}
	size := int64(binary.BigEndian.Uint32(journal[n-16:]))
	if size == 0 || size > maxPath || size > n-16 {
		return ""
	}
	name := journal[n-16-size : n-16]
	// SQLite has summed the name as signed and as unsigned bytes.
	var signed, unsigned uint32
	for _, b := range name {
		signed += uint32(int8(b))
		unsigned += uint32(b)
	}
	if sum := binary.BigEndian.Uint32(journal[n-12:]); sum != signed && sum != unsigned || !superName.Match(name) {
		return ""
	}
	return string(name)
}
