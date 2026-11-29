package fetch_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	awss3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/openSUSE/bsgo/pkg/recipe/fetch"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fixtureRepo creates a bare repo with two commits and returns its path and
// the commit ids. The second commit changes foo.spec and adds a large blob.
func fixtureRepo(t *testing.T) (bare, first, second string) {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "work")
	bare = filepath.Join(root, "repo.git")
	if err := os.MkdirAll(work, 0o750); err != nil {
		t.Fatal(err)
	}
	git(t, work, "init", "-q", "-b", "main")
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("foo.spec", "Name: foo\nVersion: 1\n")
	write("_multibuild", "<multibuild><flavor>a</flavor></multibuild>")
	write("foo.tar.gz", "tarball-1")
	git(t, work, "add", ".")
	git(t, work, "commit", "-q", "-m", "one")
	first = git(t, work, "rev-parse", "HEAD")
	write("foo.spec", "Name: foo\nVersion: 2\n")
	write("_constraints", "<constraints/>")
	write("_service", "<services/>")
	write("README", "ignored")
	write("foo.tar.gz", strings.Repeat("x", 1<<20))
	git(t, work, "add", ".")
	git(t, work, "commit", "-q", "-m", "two")
	second = git(t, work, "rev-parse", "HEAD")
	git(t, root, "clone", "-q", "--bare", work, bare)
	return bare, first, second
}

func TestFetchPinnedCommit(t *testing.T) {
	bare, first, second := fixtureRepo(t)
	f := &fetch.Fetcher{}

	got, err := f.Fetch(context.Background(), bare, first)
	if err != nil {
		t.Fatal(err)
	}
	want := fetch.Files{
		"foo.spec":    []byte("Name: foo\nVersion: 1\n"),
		"_multibuild": []byte("<multibuild><flavor>a</flavor></multibuild>"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("first commit: got %v want %v", got, want)
	}

	got, err = f.Fetch(context.Background(), bare, second)
	if err != nil {
		t.Fatal(err)
	}
	if string(got["foo.spec"]) != "Name: foo\nVersion: 2\n" || string(got["_constraints"]) != "<constraints/>" || string(got["_service"]) != "<services/>" {
		t.Errorf("second commit: got %v", got)
	}
	if _, ok := got["foo.tar.gz"]; ok {
		t.Error("source tarball must not be returned")
	}
	if _, ok := got["README"]; ok {
		t.Error("non-recipe file must not be returned")
	}
}

func TestFetchErrors(t *testing.T) {
	bare, _, _ := fixtureRepo(t)
	f := &fetch.Fetcher{}
	missing := strings.Repeat("a", 40)
	tests := []struct {
		name, url, commit string
	}{
		{"unknown commit", bare, missing},
		{"branch name", bare, "main"},
		{"abbreviated", bare, "abc1234"},
		{"empty url", "", missing},
		{"option as url", "--upload-pack=x", missing},
		{"unreachable repo", filepath.Join(t.TempDir(), "nope.git"), missing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := f.Fetch(context.Background(), tt.url, tt.commit); err == nil {
				t.Errorf("expected error, got %v", got)
			}
		})
	}
}

type countingCache struct {
	fetch.MemoryCache
	mu         sync.Mutex
	gets, puts int
}

func (c *countingCache) Get(ctx context.Context, url, commit string) (fetch.Files, bool, error) {
	c.mu.Lock()
	c.gets++
	c.mu.Unlock()
	return c.MemoryCache.Get(ctx, url, commit)
}

func (c *countingCache) Put(ctx context.Context, url, commit string, files fetch.Files) error {
	c.mu.Lock()
	c.puts++
	c.mu.Unlock()
	return c.MemoryCache.Put(ctx, url, commit, files)
}

func TestFetchUsesCache(t *testing.T) {
	bare, first, _ := fixtureRepo(t)
	cache := &countingCache{}
	f := &fetch.Fetcher{Cache: cache}
	if _, err := f.Fetch(context.Background(), bare, first); err != nil {
		t.Fatal(err)
	}
	// Remove the repository: a second fetch must be served from the cache.
	if err := os.RemoveAll(bare); err != nil {
		t.Fatal(err)
	}
	got, err := f.Fetch(context.Background(), bare, first)
	if err != nil {
		t.Fatalf("cached fetch failed: %v", err)
	}
	if string(got["foo.spec"]) != "Name: foo\nVersion: 1\n" {
		t.Errorf("got %v", got)
	}
	if cache.gets != 2 || cache.puts != 1 {
		t.Errorf("gets=%d puts=%d, want 2 and 1", cache.gets, cache.puts)
	}
}

// fakeS3 is an in-memory fetch.ObjectStore.
type fakeS3 struct {
	mu   sync.Mutex
	objs map[string][]byte
}

func (s *fakeS3) UploadFile(_ context.Context, localPath, key string) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.objs == nil {
		s.objs = map[string][]byte{}
	}
	s.objs[key] = data
	return nil
}

func (s *fakeS3) GetObject(_ context.Context, key string) (io.ReadCloser, int64, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.objs[key]
	if !ok {
		return nil, 0, "", fmt.Errorf("failed to get %s: %w", key, &awss3types.NoSuchKey{})
	}
	return io.NopCloser(bytes.NewReader(data)), int64(len(data)), "", nil
}

func TestS3Cache(t *testing.T) {
	store := &fakeS3{}
	c := &fetch.S3Cache{Store: store}
	ctx := context.Background()
	const url, commit = "https://example.com/pkg.git", "0123456789012345678901234567890123456789"

	if _, ok, err := c.Get(ctx, url, commit); err != nil || ok {
		t.Fatalf("empty cache: ok=%v err=%v", ok, err)
	}
	files := fetch.Files{"a.spec": []byte("x"), "_multibuild": []byte("y")}
	if err := c.Put(ctx, url, commit, files); err != nil {
		t.Fatal(err)
	}
	got, ok, err := c.Get(ctx, url, commit)
	if err != nil || !ok || !reflect.DeepEqual(got, files) {
		t.Fatalf("got %v ok=%v err=%v", got, ok, err)
	}
	prefix := fetch.KeyPrefix(url, commit)
	if !strings.HasPrefix(prefix, "recipes/") || !strings.HasSuffix(prefix, "/"+commit+"/") {
		t.Errorf("prefix %q", prefix)
	}
	if _, ok := store.objs[prefix+"a.spec"]; !ok {
		t.Errorf("object %sa.spec missing; have %v", prefix, keys(store.objs))
	}

	// A different url or commit is a different entry.
	if _, ok, _ := c.Get(ctx, url+"x", commit); ok {
		t.Error("different url must miss")
	}

	// An entry without its completion marker is a miss.
	delete(store.objs, prefix+".complete")
	if _, ok, err := c.Get(ctx, url, commit); ok || err != nil {
		t.Errorf("incomplete entry: ok=%v err=%v", ok, err)
	}
}

func keys(m map[string][]byte) []string {
	var k []string
	for key := range m {
		k = append(k, key)
	}
	return k
}

func TestObjectFormat(t *testing.T) {
	tests := []struct {
		commit, want string
	}{
		{strings.Repeat("a", 64), "sha256"},
		{strings.Repeat("b", 40), "sha1"},
		{"HEAD", "sha1"},
	}
	for _, tt := range tests {
		if got := fetch.ObjectFormat(tt.commit); got != tt.want {
			t.Errorf("ObjectFormat(%q) = %q, want %q", tt.commit, got, tt.want)
		}
	}
}

func TestFetchNonTipCommitFromStrictServer(t *testing.T) {
	// Like src.opensuse.org for a pinned commit that is no longer a branch
	// tip: the server refuses to serve unadvertised objects ("not our ref").
	bare, first, _ := fixtureRepo(t)
	// Protocol v2 serves reachable objects regardless of these settings;
	// v0 enforces them like the production server does.
	t.Setenv("GIT_CONFIG_PARAMETERS", "'protocol.version=0'")
	git(t, bare, "config", "uploadpack.allowFilter", "true")
	git(t, bare, "config", "uploadpack.allowAnySHA1InWant", "false")
	git(t, bare, "config", "uploadpack.allowReachableSHA1InWant", "false")
	git(t, bare, "config", "uploadpack.allowTipSHA1InWant", "false")
	tests := []struct {
		name    string
		commit  string
		wantErr bool
	}{
		{"reachable non-tip commit", first, false},
		{"unknown commit", strings.Repeat("e", len(first)), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := (&fetch.Fetcher{}).Fetch(context.Background(), "file://"+bare, tt.commit)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && string(got["foo.spec"]) != "Name: foo\nVersion: 1\n" {
				t.Errorf("got %q, want the pinned (first) commit", got["foo.spec"])
			}
		})
	}
}

// legacyPrefix is the key prefix of entries written before the selection id
// existed: recipes/<sha256(url)>/<commit>/.
const goldenSelection = "v47e30f5b"

func legacyPrefix(t *testing.T, url, commit string) string {
	t.Helper()
	cur := fetch.KeyPrefix(url, commit)
	parts := strings.Split(cur, "/") // recipes, <selection id>, <sha>, <commit>, ""
	if len(parts) != 5 || !strings.HasPrefix(parts[1], "v") {
		t.Fatalf("key prefix %q carries no selection id", cur)
	}
	return strings.Join(append([]string{parts[0]}, parts[2:]...), "/")
}

// TestLegacyCacheEntryIsRefetched ties the cache key to the file selection:
// an entry written before _service was selected must be a miss that is
// refetched and stored under the current key.
func TestLegacyCacheEntryIsRefetched(t *testing.T) {
	bare, _, second := fixtureRepo(t)
	store := &fakeS3{}
	cache := &fetch.S3Cache{Store: store}
	ctx := context.Background()
	old := legacyPrefix(t, bare, second)
	store.objs = map[string][]byte{old + "foo.spec": []byte("stale"), old + ".complete": []byte(`["foo.spec"]`)}

	if _, ok, err := cache.Get(ctx, bare, second); ok || err != nil {
		t.Fatalf("legacy entry must miss: ok=%v err=%v", ok, err)
	}
	files, err := (&fetch.Fetcher{Cache: cache}).Fetch(ctx, bare, second)
	if err != nil {
		t.Fatal(err)
	}
	if string(files["_service"]) != "<services/>" || string(files["foo.spec"]) == "stale" {
		t.Errorf("refetch returned %v", files)
	}
	if got, ok, err := cache.Get(ctx, bare, second); err != nil || !ok || len(got) != len(files)+1 {
		t.Errorf("not cached under the current rule: %v ok=%v err=%v", got, ok, err)
	}
}

// TestSelectionKeyGolden pins the key prefix. It fails whenever recipeNameRe
// or selectionRev changes: update the expected id then, which documents that
// all existing cache entries are invalidated.
func TestSelectionKeyGolden(t *testing.T) {
	const url, commit = "u", "0123456789012345678901234567890123456789"
	parts := strings.Split(fetch.KeyPrefix(url, commit), "/")
	if got, want := parts[1], goldenSelection; got != want {
		t.Errorf("selection id %s, want %s: the file selection rule changed, so cached recipe sets are stale", got, want)
	}
}

func TestFetchIncludedFiles(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	bare := filepath.Join(root, "repo.git")
	if err := os.MkdirAll(work, 0o750); err != nil {
		t.Fatal(err)
	}
	git(t, work, "init", "-q", "-b", "main")
	files := map[string]string{
		"foo.spec":     "Name: foo\n%include %{_sourcedir}/common.inc\n%{load:/x/macros.inc}\n",
		"common.inc":   "%include nested.inc\n",
		"nested.inc":   "%define a 1\n",
		"macros.inc":   "%define b 2\n",
		"unrelated.sh": "#!/bin/sh\n",
		"big.inc":      strings.Repeat("x", 100001),
		"foo.tar.gz":   "tarball",
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(work, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, work, "add", ".")
	git(t, work, "commit", "-q", "-m", "one")
	commit := git(t, work, "rev-parse", "HEAD")
	git(t, root, "clone", "-q", "--bare", work, bare)

	got, err := (&fetch.Fetcher{}).Fetch(context.Background(), bare, commit)
	if err != nil {
		t.Fatal(err)
	}
	want := fetch.Files{}
	for _, n := range []string{"foo.spec", "common.inc", "nested.inc", "macros.inc"} {
		want[n] = []byte(files[n])
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %d files %v, want %v", len(got), keys(got), keys(want))
	}
}

// includeRepo creates a bare repo whose spec includes inc and returns its
// path, the commit and a function that makes the repo unreachable.
func includeRepo(t *testing.T, spec string, others map[string]string) (bare, commit string, remove func()) {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "work")
	bare = filepath.Join(root, "repo.git")
	if err := os.MkdirAll(work, 0o750); err != nil {
		t.Fatal(err)
	}
	git(t, work, "init", "-q", "-b", "main")
	others["foo.spec"] = spec
	for n, c := range others {
		if err := os.WriteFile(filepath.Join(work, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, work, "add", ".")
	git(t, work, "commit", "-q", "-m", "one")
	commit = git(t, work, "rev-parse", "HEAD")
	git(t, root, "clone", "-q", "--bare", work, bare)
	return bare, commit, func() {
		if err := os.RemoveAll(bare); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCacheHitHealsIncludes covers entries cached before %include support:
// they are scanned without network access and refetched only when an include
// is missing, once.
func TestCacheHitHealsIncludes(t *testing.T) {
	const spec = "Name: foo\n%include %{_sourcedir}/common.inc\n"
	tests := []struct {
		name      string
		spec      string
		repo      map[string]string
		wantFetch bool
	}{
		{"no include", "Name: foo\n", map[string]string{"common.inc": "x"}, false},
		{"include not cached", spec, map[string]string{"common.inc": "x"}, true},
		{"include missing in repo", spec, map[string]string{}, true},
		{"dynamic include", "Name: foo\n%include %{name}.inc\n", map[string]string{"foo.inc": "x"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bare, commit, remove := includeRepo(t, tt.spec, tt.repo)
			cache := &countingCache{}
			ctx := context.Background()
			// A legacy entry: the spec only, no scan record.
			if err := cache.Put(ctx, bare, commit, fetch.Files{"foo.spec": []byte(tt.spec)}); err != nil {
				t.Fatal(err)
			}
			f := &fetch.Fetcher{Cache: cache, RefetchInterval: -1}
			remove() // any network use now fails
			if !tt.wantFetch {
				got, err := f.Fetch(ctx, bare, commit)
				if err != nil || len(got) != 1 {
					t.Fatalf("got %v err %v", keys(got), err)
				}
				return
			}
			if _, err := f.Fetch(ctx, bare, commit); err == nil {
				t.Fatal("expected a refetch, which fails without the repo")
			}
		})
	}
}

func TestCacheHitRefetchesOnce(t *testing.T) {
	const spec = "Name: foo\n%include common.inc\n"
	for _, tt := range []struct {
		name string
		repo map[string]string
		want []string
	}{
		{"present", map[string]string{"common.inc": "x"}, []string{"common.inc", "foo.spec"}},
		{"absent", map[string]string{}, []string{"foo.spec"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bare, commit, remove := includeRepo(t, spec, tt.repo)
			cache := &countingCache{}
			ctx := context.Background()
			if err := cache.Put(ctx, bare, commit, fetch.Files{"foo.spec": []byte(spec)}); err != nil {
				t.Fatal(err)
			}
			f := &fetch.Fetcher{Cache: cache, RefetchInterval: -1}
			got, err := f.Fetch(ctx, bare, commit)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Errorf("files %v, want %v", keys(got), tt.want)
			}
			remove()
			got, err = f.Fetch(ctx, bare, commit)
			if err != nil || len(got) != len(tt.want) {
				t.Errorf("second fetch must be served from cache: %v %v", keys(got), err)
			}
		})
	}
}
