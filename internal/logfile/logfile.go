// Package logfile keeps the log of the main process in a file of limited size.
package logfile

import (
	"errors"
	"os"
	"sync"
)

// Name is the log's name in the config directory. The one before it has ".old"
// added.
const Name = "sluice.log"

// File is an io.Writer that starts a new file when the current one is full.
type File struct {
	path string
	max  int64

	mu   sync.Mutex
	f    *os.File
	size int64
}

// Open appends to the log at path, which may grow to max bytes.
func Open(path string, max int64) (*File, error) {
	l := &File{path: path, max: max}
	return l, l.open()
}

func (l *File) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return nil
}

func (l *File) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size > 0 && l.size+int64(len(b)) > l.max {
		old := l.f
		err := os.Rename(l.path, l.path+".old")
		// It is missing if it could not be opened the last time.
		if (err == nil || errors.Is(err, os.ErrNotExist)) && l.open() == nil {
			old.Close()
		}
	}
	n, err := l.f.Write(b)
	l.size += int64(n)
	return n, err
}

// Close closes the file.
func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}
