package transfers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
)

var ErrPrefixMismatch = errors.New("部分文件与源文件前缀不一致")
var ErrRecoveryRequired = errors.New("需要重新确认传输文件")

func verifyPrefix(ctx context.Context, source, part io.ReaderAt, length int64) error {
	_, err := verifiedDigest(ctx, source, part, length)
	return err
}

func verifiedDigest(ctx context.Context, source, part io.ReaderAt, length int64) (string, error) {
	size := min(int64(BufferSize), max(0, length))
	left, right := make([]byte, size), make([]byte, size)
	hash := sha256.New()
	for offset := int64(0); offset < length; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n := int(min(int64(BufferSize), length-offset))
		if _, err := io.ReadFull(io.NewSectionReader(source, offset, int64(n)), left[:n]); err != nil {
			return "", err
		}
		if _, err := io.ReadFull(io.NewSectionReader(part, offset, int64(n)), right[:n]); err != nil {
			return "", err
		}
		if !bytes.Equal(left[:n], right[:n]) {
			return "", ErrPrefixMismatch
		}
		_, _ = hash.Write(left[:n])
		offset += int64(n)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func digest(ctx context.Context, file io.ReaderAt, length int64) (string, error) {
	hash := sha256.New()
	buffer := make([]byte, min(int64(BufferSize), max(0, length)))
	for offset := int64(0); offset < length; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n := int(min(int64(len(buffer)), length-offset))
		if _, err := io.ReadFull(io.NewSectionReader(file, offset, int64(n)), buffer[:n]); err != nil {
			return "", err
		}
		_, _ = hash.Write(buffer[:n])
		offset += int64(n)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
