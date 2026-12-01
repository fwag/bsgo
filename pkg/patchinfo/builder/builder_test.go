package builder_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openSUSE/bsgo/pkg/bininfo"
	"github.com/openSUSE/bsgo/pkg/patchinfo"
	"github.com/openSUSE/bsgo/pkg/patchinfo/builder"
	"github.com/openSUSE/bsgo/pkg/publisher"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/updateinfo"
)

// store adapts the in-memory object store of the publisher.
type store struct{ *publisher.MemoryStore }

func (s store) GetObject(ctx context.Context, key string) ([]byte, error) {
	return s.ReadObject(ctx, key)
}

func (s store) PutObject(_ context.Context, key string, data []byte) error {
	s.Set(key, data)
	return nil
}

func (s store) ListKeys(_ context.Context, prefix string) ([]string, error) {
	return s.Keys(prefix), nil
}

var prpa = buildrepo.Prpa{Project: "SUSE:SLFO:1.2", Repo: "standard", Arch: "x86_64"}

const piName = "patchinfo.20251006123844251143.90520734224245"

var now = time.Date(2025, 10, 6, 12, 38, 44, 0, time.UTC)

// addUnit stores the binaries of a unit like a finished worker job: the RPMs
// and the bininfo.json.
func addUnit(t *testing.T, s store, unit, version string, archs ...string) {
	t.Helper()
	prefix := buildrepo.ArtifactPrefix(prpa, unit)
	var list []bininfo.BinInfo
	for _, a := range archs {
		name := unit + "-" + version + "-1." + a + ".rpm"
		s.Set(prefix+name, []byte("rpm "+name))
		list = append(list, bininfo.BinInfo{Name: unit, Version: version, Release: "1", Arch: a, Filename: name, SHA256: "sha-" + name})
	}
	data, err := bininfo.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	s.Set(prefix+bininfo.FileName, data)
}

func request(t *testing.T, xml string, listed ...string) patchinfo.BuildRequest {
	t.Helper()
	pi, err := patchinfo.Parse([]byte(xml))
	if err != nil {
		t.Fatal(err)
	}
	return patchinfo.BuildRequest{
		Project: prpa.Project, Repo: prpa.Repo, Arch: prpa.Arch, Unit: piName, Tree: "tree1",
		Patchinfo: pi, Listed: listed, Now: now,
	}
}

func realXML(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "testdata", "open-vm-tools-158.xml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func keys(s store) string {
	return strings.Join(s.Keys(buildrepo.ArtifactPrefix(prpa, piName)), "\n")
}

func TestBuildFreezesBinariesAndWritesTheUpdate(t *testing.T) {
	s := store{publisher.NewMemoryStore()}
	addUnit(t, s, "open-vm-tools", "13.0.5", "x86_64", "src")
	var notified []buildrepo.Prpa
	b := &builder.Builder{Store: s, Notify: func(_ context.Context, p buildrepo.Prpa) error { notified = append(notified, p); return nil }}

	res, err := b.Build(context.Background(), request(t, realXML(t), "open-vm-tools"))
	if err != nil {
		t.Fatal(err)
	}
	prefix := buildrepo.ArtifactPrefix(prpa, piName)
	for _, f := range []string{
		"open-vm-tools-13.0.5-1.x86_64.rpm", "open-vm-tools-13.0.5-1.src.rpm",
		"bininfo.json", "snapshot.json", "updateinfo.xml", "build.log",
	} {
		if !s.Has(prefix + f) {
			t.Errorf("missing %s; have\n%s", f, keys(s))
		}
	}
	xml, _ := s.ReadObject(context.Background(), prefix+"updateinfo.xml")
	sum := sha256.Sum256(xml)
	if res.Digest != hex.EncodeToString(sum[:]) {
		t.Errorf("digest %s is not the sha256 of updateinfo.xml", res.Digest)
	}
	ups, err := updateinfo.Unmarshal(xml)
	if err != nil || len(ups) != 1 {
		t.Fatalf("%v %s", err, xml)
	}
	u := ups[0]
	if u.ID != "158" || u.Release != "SUSE SLFO 1.2" || u.Issued.Date != "1759754324" || len(u.Packages) != 2 || u.References[0].ID != "CVE-2025-41244" {
		t.Errorf("update %+v", u)
	}
	log, _ := s.ReadObject(context.Background(), prefix+"build.log")
	if string(log) != "update built succeeded 2025-10-06T12:38:44Z\n" {
		t.Errorf("log %q", log)
	}
	raw, _ := s.ReadObject(context.Background(), prefix+"bininfo.json")
	if list, err := bininfo.Unmarshal(raw); err != nil || len(list) != 2 {
		t.Errorf("bininfo %v %v", list, err)
	}
	if len(notified) != 1 || notified[0] != prpa {
		t.Errorf("notified %v", notified)
	}
}

func TestBuildKeepsTheFrozenBinariesOfAListedUnit(t *testing.T) {
	s := store{publisher.NewMemoryStore()}
	addUnit(t, s, "a", "1", "x86_64")
	b := &builder.Builder{Store: s}
	xml := `<patchinfo incident="1"><category>security</category><seperate_build_arch/></patchinfo>`
	if _, err := b.Build(context.Background(), request(t, xml, "a")); err != nil {
		t.Fatal(err)
	}
	// a is rebuilt meanwhile, b is listed now.
	addUnit(t, s, "a", "2", "x86_64")
	addUnit(t, s, "b", "1", "x86_64")
	s.TakeOps()
	if _, err := b.Build(context.Background(), request(t, xml, "a", "b")); err != nil {
		t.Fatal(err)
	}
	have := keys(s)
	if !strings.Contains(have, "a-1-1.x86_64.rpm") || strings.Contains(have, "a-2-1") || !strings.Contains(have, "b-1-1.x86_64.rpm") {
		t.Errorf("want a-1 frozen and b-1 copied, got\n%s", have)
	}
	for _, op := range s.TakeOps() {
		if strings.HasPrefix(op, "copy:") && !strings.Contains(op, "b-1-1") {
			t.Errorf("only the new unit is copied, got %s", op)
		}
	}
}

func TestBuildDropsUnitsThatAreNoLongerListed(t *testing.T) {
	s := store{publisher.NewMemoryStore()}
	addUnit(t, s, "a", "1", "x86_64")
	addUnit(t, s, "b", "1", "x86_64")
	b := &builder.Builder{Store: s}
	xml := `<patchinfo incident="1"><category>security</category><seperate_build_arch/></patchinfo>`
	if _, err := b.Build(context.Background(), request(t, xml, "a", "b")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Build(context.Background(), request(t, xml, "a")); err != nil {
		t.Fatal(err)
	}
	if have := keys(s); strings.Contains(have, "b-1-1") || !strings.Contains(have, "a-1-1") {
		t.Errorf("got\n%s", have)
	}
}

func TestBuildIsIdempotent(t *testing.T) {
	s := store{publisher.NewMemoryStore()}
	addUnit(t, s, "a", "1", "x86_64")
	b := &builder.Builder{Store: s}
	xml := `<patchinfo incident="1"><category>security</category><seperate_build_arch/></patchinfo>`
	first, err := b.Build(context.Background(), request(t, xml, "a"))
	if err != nil {
		t.Fatal(err)
	}
	s.TakeOps()
	second, err := b.Build(context.Background(), request(t, xml, "a"))
	if err != nil || first != second {
		t.Fatalf("%v %v %v", first, second, err)
	}
	for _, op := range s.TakeOps() {
		if strings.HasPrefix(op, "copy:") || strings.HasPrefix(op, "del:") {
			t.Errorf("a repeated build must not copy or delete: %s", op)
		}
	}
}

func TestBuildFailsCleanly(t *testing.T) {
	xml := `<patchinfo incident="1"><category>security</category><seperate_build_arch/></patchinfo>`
	t.Run("unit without bininfo", func(t *testing.T) {
		s := store{publisher.NewMemoryStore()}
		b := &builder.Builder{Store: s}
		if _, err := b.Build(context.Background(), request(t, xml, "gone")); err == nil {
			t.Fatal("want an error")
		}
		if keys(s) != "" {
			t.Errorf("nothing may be written, got\n%s", keys(s))
		}
	})
	t.Run("unsafe file name", func(t *testing.T) {
		s := store{publisher.NewMemoryStore()}
		data, _ := bininfo.Marshal([]bininfo.BinInfo{{Name: "a", Filename: "../x.rpm"}})
		s.Set(buildrepo.ArtifactPrefix(prpa, "a")+bininfo.FileName, data)
		b := &builder.Builder{Store: s}
		if _, err := b.Build(context.Background(), request(t, xml, "a")); err == nil || !strings.Contains(err.Error(), "invalid binary file name") {
			t.Errorf("error %v", err)
		}
	})
	t.Run("notify error", func(t *testing.T) {
		s := store{publisher.NewMemoryStore()}
		addUnit(t, s, "a", "1", "x86_64")
		b := &builder.Builder{Store: s, Notify: func(context.Context, buildrepo.Prpa) error { return errors.New("nats down") }}
		if _, err := b.Build(context.Background(), request(t, xml, "a")); err == nil || !strings.Contains(err.Error(), "nats down") {
			t.Errorf("error %v", err)
		}
	})
}

func TestBuildNoUpdateinfoWritesEmptyUpdates(t *testing.T) {
	s := store{publisher.NewMemoryStore()}
	addUnit(t, s, "a", "1", "x86_64")
	b := &builder.Builder{Store: s}
	xml := `<patchinfo incident="1"><category>no_updateinfo</category><seperate_build_arch/></patchinfo>`
	if _, err := b.Build(context.Background(), request(t, xml, "a")); err != nil {
		t.Fatal(err)
	}
	data, _ := s.ReadObject(context.Background(), buildrepo.ArtifactPrefix(prpa, piName)+"updateinfo.xml")
	if ups, err := updateinfo.Unmarshal(data); err != nil || len(ups) != 0 {
		t.Errorf("%v %s", err, data)
	}
}
