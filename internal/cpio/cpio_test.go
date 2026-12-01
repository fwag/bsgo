package cpio_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/openSUSE/bsgo/internal/cpio"
)

type entry struct {
	name string
	mode uint32
	data string
}

func write(t *testing.T, entries []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := cpio.NewWriter(&buf)
	for i, e := range entries {
		h := &cpio.Header{Name: e.name, Mode: e.mode, NLink: 1, Ino: uint32(i + 1), MTime: 1700000000 + uint32(i), Size: int64(len(e.data))}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readAll(t *testing.T, archive []byte) []entry {
	t.Helper()
	r := cpio.NewReader(bytes.NewReader(archive))
	var out []entry
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, entry{h.Name, h.Mode, string(data)})
	}
}

func TestRoundTrip(t *testing.T) {
	tests := []struct {
		name    string
		entries []entry
	}{
		{"empty archive", nil},
		{"one file", []entry{{"./a.ko", 0o100644, "module"}}},
		{"padding of data and names", []entry{
			{"./a", 0o100644, "1"}, {"./bb", 0o100755, "22"}, {"./ccc", 0o100644, "333"},
			{"./dddd", 0o100644, "4444"}, {"./eeeee/f", 0o100600, "55555"},
		}},
		{"empty file", []entry{{"./empty", 0o100644, ""}, {"./next", 0o100644, "x"}}},
		{"binary content", []entry{{"./bin", 0o100644, "\x00\xff\x04\xff\n\r"}}},
		{"non regular kept", []entry{{"./dir", 0o040755, ""}, {"./link", 0o120777, "target"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archive := write(t, tt.entries)
			if len(archive)%4 != 0 {
				t.Fatalf("archive length %d is not 4 aligned", len(archive))
			}
			got := readAll(t, archive)
			if len(got) == 0 && len(tt.entries) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.entries) {
				t.Fatalf("got %v, want %v", got, tt.entries)
			}
		})
	}
}

func TestReaderSkipsUnreadContent(t *testing.T) {
	archive := write(t, []entry{{"./a", 0o100644, "aaaaa"}, {"./b", 0o100644, "bb"}})
	r := cpio.NewReader(bytes.NewReader(archive))
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	h, err := r.Next() // content of ./a not read
	if err != nil || h.Name != "./b" {
		t.Fatalf("Next = %v, %v", h, err)
	}
}

func TestReaderRejectsMalformed(t *testing.T) {
	good := write(t, []entry{{"./a", 0o100644, "hello"}})
	tests := []struct {
		name    string
		archive []byte
	}{
		{"empty input", nil},
		{"bad magic", append([]byte("070707"), good[6:]...)},
		{"truncated header", good[:50]},
		{"truncated content", good[:112+4+2]},
		{"missing trailer", good[:len(good)-110-12]},
		{"non hex field", append(append([]byte{}, good[:6]...), append([]byte("ZZZZZZZZ"), good[14:]...)...)},
		{"name not terminated", bytes.Replace(good, []byte("./a\x00"), []byte("./ab"), 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := cpio.NewReader(bytes.NewReader(tt.archive))
			var err error
			for err == nil {
				if _, err = r.Next(); err == nil {
					_, err = io.Copy(io.Discard, r)
				}
			}
			if errors.Is(err, io.EOF) {
				t.Fatal("malformed archive read cleanly")
			}
		})
	}
}

func TestReaderBoundsName(t *testing.T) {
	h := []byte("070701" + strings.Repeat("00000000", 11) + "00100000" + "00000000")
	r := cpio.NewReader(bytes.NewReader(h))
	if _, err := r.Next(); !errors.Is(err, cpio.ErrFormat) {
		t.Fatalf("err = %v, want ErrFormat", err)
	}
}

func TestWriterRejects(t *testing.T) {
	var buf bytes.Buffer
	w := cpio.NewWriter(&buf)
	for _, h := range []*cpio.Header{{Name: ""}, {Name: "TRAILER!!!"}, {Name: "x", Size: -1}, {Name: "x", Size: 1 << 32}} {
		if err := w.WriteHeader(h); err == nil {
			t.Errorf("header %+v accepted", h)
		}
	}
	if err := w.WriteHeader(&cpio.Header{Name: "x", Size: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("abc")); err == nil {
		t.Error("write beyond the entry size accepted")
	}
	if _, err := w.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err == nil {
		t.Error("close with a short entry accepted")
	}
}

// TestGNUCpioOracle checks both directions against GNU cpio. It is skipped
// when cpio is not installed.
func TestGNUCpioOracle(t *testing.T) {
	cpioBin, err := exec.LookPath("cpio")
	if err != nil {
		t.Skip("cpio not installed")
	}
	files := []entry{
		{"./lib/modules/a.ko", 0o100644, "module a"},
		{"./lib/modules/b.ko", 0o100644, strings.Repeat("b", 4097)},
		{"./boot/vmlinuz", 0o100755, "k"},
		{"./empty", 0o100644, ""},
	}
	t.Run("GNU cpio archive read by cpio.Reader", func(t *testing.T) {
		src := t.TempDir()
		var list []string
		for _, f := range files {
			p := filepath.Join(src, f.name)
			if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(f.data), 0o600); err != nil {
				t.Fatal(err)
			}
			list = append(list, f.name)
		}
		cmd := exec.Command(cpioBin, "-H", "newc", "-o", "--quiet")
		cmd.Dir = src
		cmd.Stdin = strings.NewReader(strings.Join(list, "\n") + "\n")
		archive, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		got := readAll(t, archive)
		if len(got) != len(files) {
			t.Fatalf("read %d entries, want %d", len(got), len(files))
		}
		for i, f := range files {
			if got[i].name != strings.TrimPrefix(f.name, "./") || // GNU cpio drops a leading ./
				got[i].data != f.data || got[i].mode&cpio.ModeTypeMask != cpio.ModeRegular {
				t.Errorf("entry %d = %q mode %o (%d bytes), want %q", i, got[i].name, got[i].mode, len(got[i].data), f.name)
			}
		}
	})
	t.Run("cpio.Writer archive extracted by GNU cpio", func(t *testing.T) {
		archive := write(t, files)
		dst := t.TempDir()
		cmd := exec.Command(cpioBin, "-idm", "--quiet")
		cmd.Dir = dst
		cmd.Stdin = bytes.NewReader(archive)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cpio -i: %v\n%s", err, out)
		}
		for _, f := range files {
			data, err := os.ReadFile(filepath.Join(dst, f.name))
			if err != nil || string(data) != f.data {
				t.Errorf("%s: %v, content differs=%v", f.name, err, string(data) != f.data)
			}
		}
		lst := exec.Command(cpioBin, "-it", "--quiet")
		lst.Stdin = bytes.NewReader(archive)
		if out, err := lst.CombinedOutput(); err != nil || strings.Count(string(out), "\n") != len(files) {
			t.Fatalf("cpio -it: %v\n%s", err, out)
		}
	})
}
