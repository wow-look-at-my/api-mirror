package mirror

import _ "embed"

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dirDocs is a document resource whose ref key comes after a dir key. A
// drop by ref names a key with a gap in it.
func dirDocs(s *Spec) {
	s.Resources = append(s.Resources, &Resource{
		Name:   "dirdoc",
		Store:  StoreDocument,
		TTL:    time.Hour,
		Keys:   []Key{{Name: "owner"}, {Name: "dir"}, {Name: "ref"}},
		Reveal: &Reveal{Public: "true"},
	})
	s.Routes = append(s.Routes, &Route{
		Method: "GET", Path: "/docs/{owner}/{dir*}", Resource: "dirdoc",
		Query: []QueryParam{{Name: "ref", Type: FieldText, Key: true}},
	})
	s.Events = &Events{
		Path:            "/webhook",
		Secret:          testSecret,
		SignatureHeader: "X-Hub-Signature-256",
		TypeHeader:      "X-Event",
		List: []*Event{{
			Type:      "push",
			Resource:  "dirdoc",
			Subject:   "push:{{ .payload.owner }}",
			Unordered: true,
			Keys: []Set{
				{Field: "owner", From: "owner"},
				{Field: "ref", Expr: `{{ toJson .payload.refs }}`, Each: true},
			},
			Invalidate: &Invalidate{Reason: "the payload names changed files, never their content"},
		}},
	}
}

// A drop under a key with a gap still lets the next reader refetch and serve
// the new answer.
func TestEachKeyDropUnderAGapIsRefetched(t *testing.T) {
	var calls atomic.Int32
	e, _ := newTestEngine(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"path": r.URL.Path, "n": n}))
	}), dirDocs)

	require.Equal(t, string(OutcomeMiss), get(t, e, "/docs/acme/a/b?ref=main").Header().Get("X-Mirror-Cache"))
	require.Equal(t, string(OutcomeMiss), get(t, e, "/docs/acme/a/b?ref=dev").Header().Get("X-Mirror-Cache"))
	require.Equal(t, string(OutcomeHit), get(t, e, "/docs/acme/a/b?ref=main").Header().Get("X-Mirror-Cache"))

	deliver(t, ingestFor(t, e), "push", map[string]any{"owner": "acme", "refs": []any{"main"}})

	rec := get(t, e, "/docs/acme/a/b?ref=main")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, string(OutcomeMiss), rec.Header().Get("X-Mirror-Cache"))
	assert.Contains(t, rec.Body.String(), `"n":3`)
	assert.Equal(t, string(OutcomeHit), get(t, e, "/docs/acme/a/b?ref=dev").Header().Get("X-Mirror-Cache"), "another ref keeps its row")
}

// eachSpec drops the repo rows under every name the payload lists. The
// payload names one thing under several spellings, as a push names a ref.
func eachSpec() *Spec {
	spec := ingestSpec()
	spec.Events.List[1].Keys = []Set{
		{Field: "owner", From: "repository.owner.login"},
		{Field: "name", Expr: `{{ toJson .payload.repository.spellings }}`, Each: true},
	}
	return spec
}

func putRepoRow(t *testing.T, s *Store, owner, name string) {
	t.Helper()
	res, ok := s.Resource("repo")
	require.True(t, ok)
	require.NoError(t, s.Put(context.Background(), res, Row{"owner": owner, "name": name, "visibility": "public"}, time.Now()))
}

func TestEachKeyDropsTheRowsOfEverySpelling(t *testing.T) {
	spec := eachSpec()
	require.NoError(t, spec.validate())
	in, store := newIngest(t, spec)
	for _, name := range []string{"main", "heads/main", "", "feature"} {
		putRepoRow(t, store, "acme", name)
	}
	putRepoRow(t, store, "other", "main")

	w := deliver(t, in, "repository_deleted", repoDelivery("acme", "x", clockLate, map[string]any{
		"spellings": []any{"main", "heads/main", "", "main"},
	}))
	assert.Equal(t, http.StatusAccepted, w.Code, w.Body.String())

	assert.Nil(t, repoRow(t, store, "acme", "main"))
	assert.Nil(t, repoRow(t, store, "acme", "heads/main"))
	assert.Nil(t, repoRow(t, store, "acme", ""), "an empty string is a real value, not an absent key")
	assert.NotNil(t, repoRow(t, store, "acme", "feature"), "a spelling the payload does not list stays")
	assert.NotNil(t, repoRow(t, store, "other", "main"), "the fixed key still narrows the drop")
}

// A folded key folds each value, as it folds a single one.
func TestEachKeyFoldsEveryValue(t *testing.T) {
	spec := eachSpec()
	in, store := newIngest(t, spec)
	putRepoRow(t, store, "acme", "widget")

	deliver(t, in, "repository_deleted", repoDelivery("ACME", "x", clockLate, map[string]any{"spellings": []any{"Widget"}}))
	assert.Nil(t, repoRow(t, store, "acme", "widget"))
}

func TestEachKeyWithNoValuesDropsNothing(t *testing.T) {
	in, store := newIngest(t, eachSpec())
	putRepoRow(t, store, "acme", "main")

	w := deliver(t, in, "repository_deleted", repoDelivery("acme", "x", clockLate, map[string]any{"spellings": []any{}}))
	assert.Equal(t, http.StatusAccepted, w.Code)
	assert.NotNil(t, repoRow(t, store, "acme", "main"), "an empty list names no row, so it must not widen to the parent")
}

func TestEachKeyThatIsNotAListFailsTheDelivery(t *testing.T) {
	in, store := newIngest(t, eachSpec())
	putRepoRow(t, store, "acme", "main")

	w := deliver(t, in, "repository_deleted", repoDelivery("acme", "x", clockLate, map[string]any{"spellings": "main"}))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotNil(t, repoRow(t, store, "acme", "main"))
}

// After the drop the reader refetches, because the freshness under each
// spelling is gone too.
func TestEachKeyForgetsTheFreshnessOfEverySpelling(t *testing.T) {
	spec := eachSpec()
	in, store := newIngest(t, spec)
	res, _ := store.Resource("repo")
	for _, name := range []string{"main", ""} {
		putRepoRow(t, store, "acme", name)
		require.NoError(t, store.RecordFetched(context.Background(), Freshness{
			Kind: "repo", Key: keyString(res, map[string]string{"owner": "acme", "name": name}),
			FetchedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
		}))
	}

	deliver(t, in, "repository_deleted", repoDelivery("acme", "x", clockLate, map[string]any{"spellings": []any{"main", ""}}))

	for _, name := range []string{"main", ""} {
		f, err := store.Freshness(context.Background(), "repo", keyString(res, map[string]string{"owner": "acme", "name": name}))
		require.NoError(t, err)
		assert.Nil(t, f, "the freshness of %q is gone", name)
	}
}

func TestValidateEachKeyShape(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Spec)
		want string
	}{
		{"each needs an expr", func(s *Spec) {
			s.Events.List[1].Keys[1] = Set{Field: "name", From: "repository.name", Each: true}
		}, "needs expr="},
		{"one each key only", func(s *Spec) {
			s.Events.List[1].Keys[0] = Set{Field: "owner", Expr: `{{ toJson (list "a") }}`, Each: true}
		}, "at most one"},
		{"a write cannot fan out", func(s *Spec) {
			s.Events.List[0].Keys[1] = Set{Field: "name", Expr: `{{ toJson (list "a") }}`, Each: true}
		}, "only with <invalidate>"},
		{"a conditional invalidate cannot fan out", func(s *Spec) {
			s.Events.List[1].Invalidate.Field = "visibility"
			s.Events.List[1].Invalidate.Differs = "repository.visibility"
		}, "takes no <key each"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := eachSpec()
			tc.edit(spec)
			err := spec.validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestLoadReadsEachOnAnEventKey(t *testing.T) {
	spec, err := ParseSpec([]byte(testLoadReadsEachOnAnEventKeyXml))
	require.NoError(t, err)
	keys := spec.Events.List[0].Keys
	require.Len(t, keys, 2)
	assert.True(t, keys[1].Each)
	assert.False(t, keys[0].Each)
}

//go:embed testdata/test-load-reads-each-on-an-event-key.xml
var testLoadReadsEachOnAnEventKeyXml string
