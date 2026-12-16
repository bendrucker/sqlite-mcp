// Package querylog writes one JSON line per query to a size-rotated file.
package querylog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Entry is one logged query.
type Entry struct {
	Time       time.Time `json:"time"`
	Peer       string    `json:"peer,omitempty"`
	Caller     string    `json:"caller,omitempty"`
	Tool       string    `json:"tool"`
	Database   string    `json:"db,omitempty"`
	SQL        string    `json:"sql,omitempty"`
	Rows       int       `json:"rows"`
	Bytes      int       `json:"bytes"`
	Truncated  bool      `json:"truncated,omitempty"`
	DurationMS int64     `json:"duration_ms"`
	Error      string    `json:"error,omitempty"`
}

// Logger appends entries to a file, keeping one rotated predecessor.
// A nil *Logger discards entries.
type Logger struct {
	path    string
	maxSize int64

	mu   sync.Mutex
	f    *os.File
	size int64
}

// DefaultMaxSize is the size at which the log rotates.
const DefaultMaxSize = 10 << 20

// Open opens or creates the log at path.
func Open(path string, maxSize int64) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l := &Logger{path: path, maxSize: maxSize}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Logger) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, fi.Size()
	return nil
}

// Log writes e. Errors are dropped: logging never fails a query.
func (l *Logger) Log(e Entry) {
	if l == nil {
		return
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	b = append(b, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return
	}
	if l.size+int64(len(b)) > l.maxSize && l.size > 0 {
		l.f.Close()
		l.f = nil
		_ = os.Rename(l.path, l.path+".1")
		if err := l.open(); err != nil {
			return
		}
	}
	n, _ := l.f.Write(b)
	l.size += int64(n)
}

// Close closes the file.
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
