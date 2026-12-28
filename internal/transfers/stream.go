package transfers

import (
	"context"
	"errors"
	"hash"
	"io"
	"os"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
)

const BufferSize = 1 << 20

type StreamFile interface {
	io.ReaderAt
	io.WriterAt
	io.Closer
	Stat() (os.FileInfo, error)
	Truncate(int64) error
	Sync() error
}

// FileSystem selects either the local filesystem or the SFTP session leased
// for the current task. Remote calls have an independent operation timeout.
type FileSystem struct {
	Remote *connections.Session
}

func (f FileSystem) Open(ctx context.Context, name string, flags int) (StreamFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.Remote == nil {
		return os.OpenFile(name, flags, 0600)
	}
	var file *sftp.File
	err := f.Remote.Do(ctx, func(client *sftp.Client) error {
		var err error
		file, err = client.OpenFile(name, flags)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &remoteFile{ctx: ctx, session: f.Remote, file: file}, nil
}

type remoteFile struct {
	ctx     context.Context
	session *connections.Session
	file    *sftp.File
}

func (f *remoteFile) ReadAt(data []byte, offset int64) (n int, err error) {
	err = f.session.Do(f.ctx, func(*sftp.Client) error {
		var err error
		n, err = f.file.ReadAt(data, offset)
		return err
	})
	return
}

func (f *remoteFile) WriteAt(data []byte, offset int64) (n int, err error) {
	err = f.session.Do(f.ctx, func(*sftp.Client) error {
		var err error
		n, err = f.file.WriteAt(data, offset)
		return err
	})
	return
}

func (f *remoteFile) Stat() (info os.FileInfo, err error) {
	err = f.session.Do(f.ctx, func(*sftp.Client) error {
		var err error
		info, err = f.file.Stat()
		return err
	})
	return
}

func (f *remoteFile) Truncate(size int64) error {
	return f.session.Do(f.ctx, func(*sftp.Client) error { return f.file.Truncate(size) })
}

func (f *remoteFile) Sync() error {
	return f.session.Do(f.ctx, func(client *sftp.Client) error {
		if _, ok := client.HasExtension("fsync@openssh.com"); !ok {
			return nil
		}
		return f.file.Sync()
	})
}

func (f *remoteFile) Close() error {
	return f.session.Do(context.WithoutCancel(f.ctx), func(*sftp.Client) error { return f.file.Close() })
}

// CopyBytes sequentially writes a bounded buffer from offset through total.
// Progress is the absolute offset of contiguous writes acknowledged by the
// destination, including partial writes returned with an error.
func CopyBytes(ctx context.Context, source io.ReaderAt, target io.WriterAt, offset, total int64, progress func(int64) error) (int64, error) {
	return copyBytes(ctx, source, target, offset, total, progress, nil)
}

func copyBytes(ctx context.Context, source io.ReaderAt, target io.WriterAt, offset, total int64, progress func(int64) error, transferred hash.Hash) (int64, error) {
	if offset < 0 || total < offset {
		return offset, errors.New("invalid transfer byte range")
	}
	buffer := make([]byte, min(int64(BufferSize), total-offset))
	for offset < total {
		if err := ctx.Err(); err != nil {
			return offset, err
		}
		request := int(min(int64(len(buffer)), total-offset))
		n, readErr := source.ReadAt(buffer[:request], offset)
		if n < 0 || n > request {
			return offset, errors.New("invalid read count")
		}
		written := 0
		for written < n {
			if err := ctx.Err(); err != nil {
				return offset, err
			}
			count, writeErr := target.WriteAt(buffer[written:n], offset)
			if count < 0 || count > n-written {
				return offset, errors.New("invalid write count")
			}
			if transferred != nil && count > 0 {
				_, _ = transferred.Write(buffer[written : written+count])
			}
			written += count
			offset += int64(count)
			if count > 0 && progress != nil {
				if err := progress(offset); err != nil {
					return offset, err
				}
			}
			if writeErr != nil {
				return offset, writeErr
			}
			if count == 0 {
				return offset, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				if offset == total {
					return offset, nil
				}
				return offset, io.ErrUnexpectedEOF
			}
			return offset, readErr
		}
		if n == 0 {
			return offset, io.ErrNoProgress
		}
	}
	return offset, nil
}
