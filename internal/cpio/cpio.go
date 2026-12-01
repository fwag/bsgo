// Package cpio reads and writes the SVR4 "newc" cpio format ("070701"), the
// archive format of OBS rsasign files (pesign-obs-integration creates them
// with "find . -type f | cpio -H newc -o" and obs-sign "--bulk-cpio" answers
// with a second archive of the same layout). The API follows archive/tar:
// entries are streamed, nothing is held in memory, which matters because
// kernel archives are over a gigabyte.
//
// Only what rsasign needs is supported: the "070701" and "070702" (CRC,
// checksum not verified) magics on read, "070701" on write, and entry sizes
// up to 4 GiB - 1, the newc limit.
package cpio

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
)

const (
	headerLen   = 110
	magicNoCRC  = "070701"
	magicCRC    = "070702"
	trailerName = "TRAILER!!!"
	// maxNameLen bounds the name field so a corrupt header cannot make the
	// reader allocate without limit (Linux PATH_MAX).
	maxNameLen = 4096

	// File type bits of Header.Mode.
	ModeTypeMask = 0o170000
	ModeRegular  = 0o100000
	ModeDir      = 0o040000
	ModeSymlink  = 0o120000
)

// ErrFormat reports an archive that is not valid newc cpio.
var ErrFormat = errors.New("invalid cpio archive")

// Header describes one archive entry.
type Header struct {
	Name      string
	Ino       uint32
	Mode      uint32
	UID       uint32
	GID       uint32
	NLink     uint32
	MTime     uint32
	Size      int64
	DevMajor  uint32
	DevMinor  uint32
	RdevMajor uint32
	RdevMinor uint32
}

// IsRegular reports whether the entry is a regular file.
func (h *Header) IsRegular() bool { return h.Mode&ModeTypeMask == ModeRegular }

func pad4(n int64) int64 { return (4 - n%4) % 4 }

// Reader streams the entries of an archive.
type Reader struct {
	r       io.Reader
	content io.LimitedReader
	padding int64
	done    bool
}

// NewReader returns a Reader of the archive in r.
func NewReader(r io.Reader) *Reader { return &Reader{r: r} }

// Next advances to the next entry and returns its header. It returns io.EOF
// at the TRAILER!!! entry. Content of the previous entry that was not read is
// skipped.
func (rd *Reader) Next() (*Header, error) {
	if rd.done {
		return nil, io.EOF
	}
	if err := rd.skipEntry(); err != nil {
		return nil, err
	}
	var raw [headerLen]byte
	if _, err := io.ReadFull(rd.r, raw[:]); err != nil {
		return nil, headerErr(err)
	}
	h, namesize, err := parseHeader(raw[:])
	if err != nil {
		return nil, err
	}
	name := make([]byte, namesize)
	if _, err := io.ReadFull(rd.r, name); err != nil {
		return nil, headerErr(err)
	}
	if _, err := io.CopyN(io.Discard, rd.r, pad4(headerLen+namesize)); err != nil {
		return nil, headerErr(err)
	}
	if name[namesize-1] != 0 || bytes.IndexByte(name, 0) != int(namesize-1) {
		return nil, fmt.Errorf("%w: entry name is not NUL terminated", ErrFormat)
	}
	h.Name = string(name[:namesize-1])
	if h.Name == trailerName {
		rd.done = true
		return nil, io.EOF
	}
	rd.content = io.LimitedReader{R: rd.r, N: h.Size}
	rd.padding = pad4(h.Size)
	return h, nil
}

func headerErr(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: truncated before the TRAILER!!! entry", ErrFormat)
	}
	return err
}

func (rd *Reader) skipEntry() error {
	if _, err := io.Copy(io.Discard, &rd.content); err != nil {
		return err
	}
	if rd.content.N > 0 {
		return fmt.Errorf("%w: truncated entry content", ErrFormat)
	}
	if _, err := io.CopyN(io.Discard, rd.r, rd.padding); err != nil {
		return headerErr(err)
	}
	rd.padding = 0
	return nil
}

// Read reads the content of the current entry. It returns io.EOF at the end
// of the entry and io.ErrUnexpectedEOF when the archive is cut short.
func (rd *Reader) Read(p []byte) (int, error) {
	n, err := rd.content.Read(p)
	if errors.Is(err, io.EOF) && rd.content.N > 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func parseHeader(raw []byte) (*Header, int64, error) {
	magic := string(raw[:6])
	if magic != magicNoCRC && magic != magicCRC {
		return nil, 0, fmt.Errorf("%w: bad magic %q", ErrFormat, magic)
	}
	var f [13]uint32
	for i := range f {
		v, err := strconv.ParseUint(string(raw[6+8*i:14+8*i]), 16, 32)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: bad header field %d", ErrFormat, i)
		}
		f[i] = uint32(v)
	}
	namesize := int64(f[11])
	if namesize < 1 || namesize > maxNameLen {
		return nil, 0, fmt.Errorf("%w: name size %d out of range", ErrFormat, namesize)
	}
	return &Header{
		Ino: f[0], Mode: f[1], UID: f[2], GID: f[3], NLink: f[4], MTime: f[5], Size: int64(f[6]),
		DevMajor: f[7], DevMinor: f[8], RdevMajor: f[9], RdevMinor: f[10],
	}, namesize, nil
}

// Writer writes an archive entry by entry.
type Writer struct {
	w       io.Writer
	left    int64
	padding int64
	err     error
	closed  bool
}

// NewWriter returns a Writer to w.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// WriteHeader finishes the current entry and starts a new one; exactly
// h.Size bytes must be written before the next WriteHeader or Close.
func (wr *Writer) WriteHeader(h *Header) error {
	if err := wr.finishEntry(); err != nil {
		return err
	}
	if h.Name == "" || h.Name == trailerName || len(h.Name)+1 > maxNameLen {
		return fmt.Errorf("cpio: invalid entry name %q", h.Name)
	}
	if h.Size < 0 || h.Size > 0xffffffff {
		return fmt.Errorf("cpio: entry %q size %d does not fit the newc format", h.Name, h.Size)
	}
	return wr.writeHeader(h, h.Size)
}

func (wr *Writer) writeHeader(h *Header, size int64) error {
	namesize := int64(len(h.Name) + 1)
	buf := make([]byte, 0, headerLen+namesize+3)
	buf = append(buf, magicNoCRC...)
	for _, v := range []int64{
		int64(h.Ino), int64(h.Mode), int64(h.UID), int64(h.GID), int64(h.NLink), int64(h.MTime), size,
		int64(h.DevMajor), int64(h.DevMinor), int64(h.RdevMajor), int64(h.RdevMinor), namesize, 0,
	} {
		buf = append(buf, fmt.Sprintf("%08X", v)...)
	}
	buf = append(buf, h.Name...)
	buf = append(buf, 0)
	buf = append(buf, make([]byte, pad4(int64(len(buf))))...)
	if _, err := wr.w.Write(buf); err != nil {
		wr.err = err
		return err
	}
	wr.left, wr.padding = size, pad4(size)
	return nil
}

// Write writes content of the current entry.
func (wr *Writer) Write(p []byte) (int, error) {
	if wr.err != nil {
		return 0, wr.err
	}
	if int64(len(p)) > wr.left {
		return 0, fmt.Errorf("cpio: write of %d bytes exceeds the entry size", len(p))
	}
	n, err := wr.w.Write(p)
	wr.left -= int64(n)
	if err != nil {
		wr.err = err
	}
	return n, err
}

func (wr *Writer) finishEntry() error {
	if wr.err != nil {
		return wr.err
	}
	if wr.left > 0 {
		return fmt.Errorf("cpio: entry is %d bytes short", wr.left)
	}
	if wr.padding > 0 {
		if _, err := wr.w.Write(make([]byte, wr.padding)); err != nil {
			wr.err = err
			return err
		}
		wr.padding = 0
	}
	return nil
}

// Close finishes the last entry and writes the TRAILER!!! entry. It does not
// close the underlying writer and does not pad the archive to 512 bytes
// (obs-sign does not either; cpio -i accepts it).
func (wr *Writer) Close() error {
	if wr.closed {
		return wr.err
	}
	wr.closed = true
	if err := wr.finishEntry(); err != nil {
		return err
	}
	return wr.writeHeader(&Header{Name: trailerName, NLink: 1}, 0)
}
