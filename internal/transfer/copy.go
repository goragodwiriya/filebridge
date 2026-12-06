package transfer

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
)

// ChunkSize is how much one read or write asks for. Over SFTP a 2 MB call is
// split into 64 pipelined 32 KB requests, which is what keeps a long link full.
const ChunkSize = 2 << 20

var bufferPool = sync.Pool{New: func() any {
	b := make([]byte, ChunkSize)
	return &b
}}

// copyStream moves src into dst. Reading and writing run side by side - while
// one chunk is being written to the target the next is already coming off the
// source - so a server-to-server copy runs at the slower link's speed rather
// than the sum of both round trips.
//
// progress is called after each chunk lands and may return false to stop.
func copyStream(ctx context.Context, dst io.Writer, src io.Reader, progress func(int64) bool) (int64, error) {
	if out, ok := dst.(*os.File); ok {
		if in, ok := src.(*os.File); ok {
			return copyFiles(ctx, out, in, progress)
		}
	}

	type chunk struct {
		buf *[]byte
		n   int
	}
	const depth = 3
	filled := make(chan chunk, depth)
	free := make(chan *[]byte, depth+1)
	for i := 0; i < depth+1; i++ {
		free <- bufferPool.Get().(*[]byte)
	}
	defer func() {
		for {
			select {
			case b := <-free:
				bufferPool.Put(b)
			default:
				return
			}
		}
	}()

	readErr := make(chan error, 1)
	stop := make(chan struct{})
	go func() {
		defer close(filled)
		for {
			var buf *[]byte
			select {
			case buf = <-free:
			case <-stop:
				readErr <- nil
				return
			}
			n, err := io.ReadFull(src, *buf)
			if n > 0 {
				select {
				case filled <- chunk{buf, n}:
				case <-stop:
					readErr <- nil
					return
				}
			} else {
				free <- buf
			}
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					err = nil
				}
				readErr <- err
				return
			}
			if ctx.Err() != nil {
				readErr <- ctx.Err()
				return
			}
		}
	}()

	// A failed write returns at once: the reader may be parked in a network
	// read, and the caller closing the source is what wakes it up again.
	var written int64
	for c := range filled {
		if _, err := dst.Write((*c.buf)[:c.n]); err != nil {
			close(stop)
			return written, err
		}
		written += int64(c.n)
		if !progress(int64(c.n)) {
			close(stop)
			return written, context.Canceled
		}
		free <- c.buf
	}
	err := <-readErr
	if err == nil {
		err = ctx.Err()
	}
	return written, err
}

// copyFiles is the local-to-local path: io.CopyN between two *os.File lets the
// kernel move the bytes (copy_file_range, reflinks on btrfs/XFS) without them
// ever entering this process. Slices keep progress and cancel responsive.
func copyFiles(ctx context.Context, dst, src *os.File, progress func(int64) bool) (int64, error) {
	const slice = 32 << 20
	var written int64
	for {
		n, err := io.CopyN(dst, src, slice)
		written += n
		if n > 0 && !progress(n) {
			return written, context.Canceled
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return written, nil
			}
			return written, err
		}
		if ctx.Err() != nil {
			return written, ctx.Err()
		}
	}
}
