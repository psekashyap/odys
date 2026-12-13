package oracle

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
)

// Streaming oracle output (G4): the brain-safe view is never buffered.

// FieldDigest is the compacted digest of one top-level field of a JSON
// object read as a stream.
type FieldDigest struct {
	SHA256 string
	Bytes  int64
	Found  bool
}

// DigestField streams the JSON object in r and returns the sha256 of the
// named top-level field's value with insignificant whitespace removed
// (exactly json.Compact of the value). The compacted value is also written
// to tee when tee is non-nil. Memory is constant: only the current key is
// held. The rest of r is consumed and checked to be a single object.
func DigestField(r io.Reader, field string, tee io.Writer) (FieldDigest, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	h := sha256.New()
	var out FieldDigest
	w := io.Writer(h)
	if tee != nil {
		w = io.MultiWriter(h, tee)
	}
	cw := &countWriter{w: w}
	var (
		depth     int
		inString  bool
		escaped   bool
		capturing bool
		readKey   bool // inside a depth-1 key string
		key       bytes.Buffer
		lastKey   string
		afterKey  bool // a depth-1 key was read, waiting for ':'
		started   bool
		done      bool
		pending   []byte
	)
	flush := func() error {
		if len(pending) > 0 {
			_, err := cw.Write(pending)
			pending = pending[:0]

			return err
		}

		return nil
	}
	for {
		c, err := br.ReadByte()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		if done {
			if !isSpace(c) {
				return out, fmt.Errorf("oracle output: trailing data")
			}

			continue
		}
		// the captured value ends at the first ',' or '}' back at depth 1
		if capturing && !inString && depth == 1 && (c == ',' || c == '}') {
			capturing = false
			if err := flush(); err != nil {
				return out, err
			}
		}
		if capturing && (inString || !isSpace(c)) {
			pending = append(pending, c)
			if len(pending) >= 32<<10 {
				if err := flush(); err != nil {
					return out, err
				}
			}
		}
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
				if readKey {
					readKey = false
					lastKey = key.String()
					afterKey = true
				}
			default:
				if readKey && key.Len() < 256 {
					key.WriteByte(c)
				}
			}

			continue
		}
		switch c {
		case '"':
			inString = true
			if depth == 1 && !afterKey && !capturing {
				readKey = true
				key.Reset()
			}
		case ':':
			if depth == 1 && afterKey {
				afterKey = false
				if lastKey == field && !out.Found {
					capturing, out.Found = true, true
				}
			}
		case '{', '[':
			if depth == 0 {
				if c != '{' || started {
					return out, fmt.Errorf("oracle output: not a single object")
				}
				started = true
			}
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				done = true
			}
		case ',':
			if depth == 1 {
				afterKey = false
			}
		default:
			if depth == 0 && !isSpace(c) {
				return out, fmt.Errorf("oracle output: not an object")
			}
		}
	}
	if !started || depth != 0 || inString {
		return out, fmt.Errorf("oracle output: not a single complete object")
	}
	if err := flush(); err != nil {
		return out, err
	}
	out.SHA256, out.Bytes = hex.EncodeToString(h.Sum(nil)), cw.n

	return out, nil
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)

	return n, err
}

// InspectStream runs `episode-inspect --<mode> <store> <id>` and hands its
// stdout to consume as a stream; stderr is kept (bounded) for the code.
func InspectStream(binDir, mode, store, id string, consume func(io.Reader) error) (Run, error) {
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(binDir, "episode-inspect"), "--"+mode, store, id)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent"}
	var errb limitedBuffer
	cmd.Stderr = &errb
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Run{}, err
	}
	if err := cmd.Start(); err != nil {
		return Run{}, err
	}
	cerr := consume(stdout)
	_, _ = io.Copy(io.Discard, stdout)
	werr := cmd.Wait()
	if ctx.Err() != nil {
		return Run{}, fmt.Errorf("oracle: episode-inspect exceeded %v", Timeout)
	}
	r := Run{Stderr: errb.String()}
	var ee *exec.ExitError
	switch {
	case werr == nil:
	case errors.As(werr, &ee):
		r.Exit = ee.ExitCode()
	default:
		return r, werr
	}

	return r, cerr
}

// limitedBuffer keeps the first 64 KiB written to it.
type limitedBuffer struct{ bytes.Buffer }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := 64<<10 - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(len(p), room)])
	}

	return len(p), nil
}
