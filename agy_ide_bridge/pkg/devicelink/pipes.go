package devicelink

import (
	"errors"
	"os"
)

// Only for the direct Kotlin child. Never read credentials from argv, a
// terminal, a redirected regular file, or the legacy lifecycle socket.
type pipes struct{ in, out *os.File }

func (p pipes) Read(b []byte) (int, error)  { return p.in.Read(b) }
func (p pipes) Write(b []byte) (int, error) { return p.out.Write(b) }
func (p pipes) Close() error                { return errors.Join(p.in.Close(), p.out.Close()) }

func parentPipes() (*pipes, error) {
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		s, err := f.Stat()
		if err != nil || s.Mode()&os.ModeNamedPipe == 0 {
			return nil, errOptions
		}
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		return nil, err
	}
	p, err := interruptiblePipes(os.Stdin, os.Stdout, null)
	if err != nil {
		null.Close()
		return nil, err
	}
	return p, nil
}
