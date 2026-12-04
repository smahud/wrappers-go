// Parity: shared test fakes (in-memory Persister mirroring the SQLite profile/alias store) | MODEL-025, MODEL-026, MODEL-040
package model

import (
	"encoding/json"
	"errors"
	"io/fs"
	"sort"
	"sync"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// fakePersister is an in-memory Persister keeping the documents as the SQLite store would (profile JSON text).
type fakePersister struct {
	mu        sync.Mutex
	profiles  map[string]string // canonical id -> profile json (ensure_ascii=False)
	aliases   map[string]AliasBinding
	saveCalls int
	failSave  bool
	failLoad  bool
}

func newFakePersister() *fakePersister {
	return &fakePersister{profiles: map[string]string{}, aliases: map[string]AliasBinding{}}
}

func (f *fakePersister) LoadProfiles(provider string) ([]ModelProfile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failLoad {
		return nil, errors.New("load failed")
	}
	ids := make([]string, 0, len(f.profiles))
	for id := range f.profiles {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []ModelProfile
	for _, id := range ids {
		p, err := ParseProfile([]byte(f.profiles[id]))
		if err != nil || p.Provider != provider {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func (f *fakePersister) LoadAliases(provider string) ([]AliasBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.aliases))
	for k := range f.aliases {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []AliasBinding
	for _, k := range keys {
		out = append(out, f.aliases[k])
	}
	return out, nil
}

func (f *fakePersister) SaveProfiles(provider string, ps []ModelProfile) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCalls++
	if f.failSave {
		return errors.New("save failed")
	}
	for _, p := range ps {
		b, err := p.JSON(jsonedit.SSEData)
		if err != nil {
			return err
		}
		f.profiles[p.CanonicalID] = string(b)
	}
	return nil
}

func (f *fakePersister) SaveAlias(provider string, b AliasBinding) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSave {
		return errors.New("save failed")
	}
	f.aliases[b.ScopeType+"\x00"+b.ScopeID+"\x00"+b.Alias] = b
	return nil
}

func (f *fakePersister) ContextObservationsMap() (map[string][]ContextObservation, error) {
	return map[string][]ContextObservation{}, nil
}

func (f *fakePersister) EffectiveStatusMap(accountScope, endpoint string) (map[string]*jsonedit.Obj, error) {
	return map[string]*jsonedit.Obj{}, nil
}

func (f *fakePersister) GetEffectiveStatus(modelID, accountScope string) (*jsonedit.Obj, bool, error) {
	return nil, false, nil
}

func (f *fakePersister) GetModelStatus(modelID, accountScope, endpoint string) (*jsonedit.Obj, bool, error) {
	return nil, false, nil
}

func (f *fakePersister) GetRecentNegativeScopes(model string, ttlSec float64) map[string]float64 {
	return map[string]float64{}
}

func (f *fakePersister) RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string) error {
	return nil
}

// rawAliasPersister injects alias rows exactly as stored (used to simulate a hand-edited database).
type rawAliasPersister struct {
	fakePersister
	rows []AliasBinding
}

func (r *rawAliasPersister) LoadAliases(string) ([]AliasBinding, error) { return r.rows, nil }

func mustLocal(t testing.TB, provider string, opts Options) *Local {
	t.Helper()
	l, err := NewLocal(provider, opts)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func obj(t testing.TB, doc string) *jsonedit.Obj {
	t.Helper()
	o, err := jsonedit.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse %s: %v", doc, err)
	}
	return o
}

func entries(t testing.TB, docs ...string) []CatalogEntry {
	t.Helper()
	var out []CatalogEntry
	for _, d := range docs {
		out = append(out, EntryFromRaw(json.RawMessage(d)))
	}
	return out
}

func encObj(t testing.TB, o *jsonedit.Obj) string {
	t.Helper()
	b, err := o.Encode(jsonedit.SSEData)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func i64p(v int64) *int64 { return &v }

func readDirNames(fsys fs.FS, dir string) ([]string, error) {
	ents, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out, nil
}

func mustObj(doc string) *jsonedit.Obj {
	o, err := jsonedit.Parse([]byte(doc))
	if err != nil {
		panic(err)
	}
	return o
}
