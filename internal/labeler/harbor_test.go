package labeler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "robot$labeler" || pass != "secret" {
			t.Errorf("missing or wrong basic auth on %s %s", r.Method, r.URL)
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL, "robot$labeler", "secret")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c.retryDelay = 0
	return c
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func TestGlobalLabels(t *testing.T) {
	t.Run("FindGlobalLabel returns not found without creating", func(t *testing.T) {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v2.0/labels" {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			}
			writeJSON(w, []map[string]any{})
		})
		id, found, err := c.FindGlobalLabel(context.Background(), "running-prod")
		if err != nil || found || id != 0 {
			t.Fatalf("FindGlobalLabel = (%d, %t, %v), want (0, false, nil)", id, found, err)
		}
	})

	t.Run("EnsureGlobalLabel finds existing", func(t *testing.T) {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if q := r.URL.Query(); q.Get("name") != "running-prod" || q.Get("scope") != "g" {
				t.Errorf("unexpected query: %s", r.URL.RawQuery)
			}
			writeJSON(w, []map[string]any{{"id": 7, "name": "running-prod", "scope": "g"}})
		})
		id, err := c.EnsureGlobalLabel(context.Background(), "running-prod")
		if err != nil || id != 7 {
			t.Fatalf("EnsureGlobalLabel = (%d, %v), want (7, nil)", id, err)
		}
	})

	t.Run("EnsureGlobalLabel creates when missing and tolerates 409 race", func(t *testing.T) {
		for _, status := range []int{http.StatusCreated, http.StatusConflict} {
			created := false
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v2.0/labels":
					if !created {
						writeJSON(w, []map[string]any{})
						return
					}
					writeJSON(w, []map[string]any{{"id": 9, "name": "running-prod", "scope": "g"}})
				case r.Method == http.MethodPost && r.URL.Path == "/api/v2.0/labels":
					created = true
					w.WriteHeader(status)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
			})
			id, err := c.EnsureGlobalLabel(context.Background(), "running-prod")
			if err != nil || id != 9 || !created {
				t.Fatalf("status=%d: EnsureGlobalLabel = (%d, %v, created=%t), want (9, nil, true)", status, id, err, created)
			}
		}
	})
}

func TestListAllLabeledArtifacts(t *testing.T) {
	t.Run("double-encodes nested repos and records proxy-cache projects", func(t *testing.T) {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/api/v2.0/projects":
				writeJSON(w, []map[string]any{
					{"name": "team", "registry_id": nil},
					{"name": "docker-hub", "registry_id": 5},
				})
			case "/api/v2.0/projects/team/repositories":
				writeJSON(w, []map[string]any{{"name": "team/sub/app"}})
			case "/api/v2.0/projects/docker-hub/repositories":
				writeJSON(w, []map[string]any{})
			case "/api/v2.0/projects/team/repositories/sub%252Fapp/artifacts":
				if q := r.URL.Query().Get("q"); q != "labels=(7)" {
					t.Errorf("q = %q, want labels=(7)", q)
				}
				writeJSON(w, []map[string]any{{"digest": digA}})
			default:
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.EscapedPath())
				http.NotFound(w, r)
			}
		})

		sweep, err := c.ListAllLabeledArtifacts(context.Background(), 7)
		if err != nil {
			t.Fatalf("ListAllLabeledArtifacts: %v", err)
		}
		want := ArtifactRef{Project: "team", Repository: "sub/app", Digest: digA}
		if len(sweep.Refs) != 1 || sweep.Refs[0] != want {
			t.Errorf("Refs = %v, want [%v]", sweep.Refs, want)
		}
		if !sweep.ProjectsListed || !sweep.IsProxyCacheProject("docker-hub") || sweep.IsProxyCacheProject("team") {
			t.Errorf("unexpected proxy classification: %+v", sweep)
		}
	})

	t.Run("paginates projects, repositories, and artifacts", func(t *testing.T) {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			page := r.URL.Query().Get("page")
			switch r.URL.EscapedPath() + ":" + page {
			case "/api/v2.0/projects:1":
				writeJSON(w, []map[string]any{{"name": "p1"}, {"name": "p2"}})
			case "/api/v2.0/projects:2":
				writeJSON(w, []map[string]any{{"name": "team"}})
			case "/api/v2.0/projects/p1/repositories:1", "/api/v2.0/projects/p2/repositories:1":
				writeJSON(w, []map[string]any{})
			case "/api/v2.0/projects/team/repositories:1":
				writeJSON(w, []map[string]any{{"name": "team/r1"}, {"name": "team/r2"}})
			case "/api/v2.0/projects/team/repositories:2":
				writeJSON(w, []map[string]any{{"name": "team/target"}})
			case "/api/v2.0/projects/team/repositories/r1/artifacts:1", "/api/v2.0/projects/team/repositories/r2/artifacts:1":
				writeJSON(w, []map[string]any{})
			case "/api/v2.0/projects/team/repositories/target/artifacts:1":
				writeJSON(w, []map[string]any{{"digest": digA}, {"digest": digA}})
			case "/api/v2.0/projects/team/repositories/target/artifacts:2":
				writeJSON(w, []map[string]any{{"digest": digB}})
			default:
				t.Errorf("unexpected request: %s %s?%s", r.Method, r.URL.EscapedPath(), r.URL.RawQuery)
				http.NotFound(w, r)
			}
		})
		c.pageSize = 2

		sweep, err := c.ListAllLabeledArtifacts(context.Background(), 7)
		if err != nil {
			t.Fatalf("ListAllLabeledArtifacts: %v", err)
		}
		if len(sweep.Refs) != 3 || sweep.Refs[2] != (ArtifactRef{Project: "team", Repository: "target", Digest: digB}) {
			t.Errorf("Refs = %v", sweep.Refs)
		}
	})

	t.Run("partial project failure returns remaining results", func(t *testing.T) {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/api/v2.0/projects":
				writeJSON(w, []map[string]any{{"name": "broken"}, {"name": "ok"}})
			case "/api/v2.0/projects/broken/repositories":
				w.WriteHeader(http.StatusForbidden)
			case "/api/v2.0/projects/ok/repositories":
				writeJSON(w, []map[string]any{{"name": "ok/app"}})
			case "/api/v2.0/projects/ok/repositories/app/artifacts":
				writeJSON(w, []map[string]any{{"digest": digA}})
			default:
				http.NotFound(w, r)
			}
		})

		sweep, err := c.ListAllLabeledArtifacts(context.Background(), 7)
		if err == nil || !sweep.ProjectsListed || len(sweep.Refs) != 1 {
			t.Errorf("got (%+v, %v), want partial sweep with error", sweep, err)
		}
	})

	t.Run("project listing failure yields unclassified zero sweep", func(t *testing.T) {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})

		sweep, err := c.ListAllLabeledArtifacts(context.Background(), 7)
		if err == nil || sweep.ProjectsListed || sweep.IsProxyCacheProject("docker-hub") {
			t.Errorf("got (%+v, %v), want unclassified zero sweep with error", sweep, err)
		}
	})
}

func TestAddAndRemoveLabel(t *testing.T) {
	ref := ArtifactRef{Project: "backend", Repository: "api", Digest: digA}

	t.Run("AddLabel posts label id", func(t *testing.T) {
		var body map[string]any
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			wantPath := "/api/v2.0/projects/backend/repositories/api/artifacts/" + digA + "/labels"
			if r.Method != http.MethodPost || r.URL.EscapedPath() != wantPath {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.EscapedPath())
			}
			json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusOK)
		})
		if err := c.AddLabel(context.Background(), ref, 7); err != nil || body["id"] != float64(7) {
			t.Fatalf("AddLabel = (%v, body=%v)", err, body)
		}
	})

	t.Run("AddLabel 409 is success, 404 is ErrArtifactNotFound", func(t *testing.T) {
		c409 := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusConflict) })
		if err := c409.AddLabel(context.Background(), ref, 7); err != nil {
			t.Fatalf("AddLabel on 409: %v", err)
		}
		c404 := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
		if err := c404.AddLabel(context.Background(), ref, 7); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("AddLabel on 404 = %v, want ErrArtifactNotFound", err)
		}
	})

	t.Run("RemoveLabel deletes label and treats 404 as success", func(t *testing.T) {
		for _, status := range []int{http.StatusOK, http.StatusNotFound} {
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				wantPath := "/api/v2.0/projects/backend/repositories/api/artifacts/" + digA + "/labels/7"
				if r.Method != http.MethodDelete || r.URL.EscapedPath() != wantPath {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.EscapedPath())
				}
				w.WriteHeader(status)
			})
			if err := c.RemoveLabel(context.Background(), ref, 7); err != nil {
				t.Fatalf("RemoveLabel on %d: %v", status, err)
			}
		}
	})
}

func TestRetries(t *testing.T) {
	t.Run("retries on 5xx", func(t *testing.T) {
		attempts := 0
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			attempts++
			if attempts == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			writeJSON(w, []map[string]any{{"id": 7, "name": "running-prod", "scope": "g"}})
		})
		id, err := c.EnsureGlobalLabel(context.Background(), "running-prod")
		if err != nil || id != 7 || attempts != 2 {
			t.Fatalf("got (id=%d, err=%v, attempts=%d), want (7, nil, 2)", id, err, attempts)
		}
	})

	t.Run("does not retry on 4xx", func(t *testing.T) {
		attempts := 0
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			attempts++
			w.WriteHeader(http.StatusForbidden)
		})
		if _, err := c.EnsureGlobalLabel(context.Background(), "running-prod"); err == nil || attempts != 1 {
			t.Fatalf("got (err=%v, attempts=%d), want (error, 1)", err, attempts)
		}
	})
}
