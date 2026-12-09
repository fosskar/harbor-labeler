package labeler

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

const (
	digA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type fakeHarbor struct {
	labelID          int64
	labelFound       bool
	labeled          []ArtifactRef
	listErr          error
	proxyProjects    map[string]struct{}
	projectsUnlisted bool
	failAdd          map[string]error

	ensuredName string
	added       []ArtifactRef
	removed     []ArtifactRef
}

func (f *fakeHarbor) FindGlobalLabel(ctx context.Context, name string) (int64, bool, error) {
	return f.labelID, f.labelFound, nil
}

func (f *fakeHarbor) EnsureGlobalLabel(ctx context.Context, name string) (int64, error) {
	f.ensuredName = name
	return f.labelID, nil
}

func (f *fakeHarbor) ListAllLabeledArtifacts(ctx context.Context, labelID int64) (LabeledArtifacts, error) {
	if labelID != f.labelID {
		return LabeledArtifacts{}, fmt.Errorf("unexpected label id %d", labelID)
	}
	return LabeledArtifacts{
		Refs:           f.labeled,
		ProxyProjects:  f.proxyProjects,
		ProjectsListed: !f.projectsUnlisted,
	}, f.listErr
}

func (f *fakeHarbor) AddLabel(ctx context.Context, ref ArtifactRef, labelID int64) error {
	if err := f.failAdd[ref.String()]; err != nil {
		return err
	}
	f.added = append(f.added, ref)
	return nil
}

func (f *fakeHarbor) RemoveLabel(ctx context.Context, ref ArtifactRef, labelID int64) error {
	f.removed = append(f.removed, ref)
	return nil
}

type fakeDiscovery struct {
	images []ArtifactRef
	err    error
}

func (f *fakeDiscovery) RunningImages(ctx context.Context) ([]ArtifactRef, error) {
	return f.images, f.err
}

func TestPlanChanges(t *testing.T) {
	api := ArtifactRef{Project: "backend", Repository: "api", Digest: digA}
	worker := ArtifactRef{Project: "backend", Repository: "worker", Digest: digB}
	old := ArtifactRef{Project: "backend", Repository: "old", Digest: digB}

	tests := []struct {
		name            string
		running         []ArtifactRef
		labeled         []ArtifactRef
		listingComplete bool
		want            plan
	}{
		{
			name:            "attaches missing in running order",
			running:         []ArtifactRef{api, worker},
			listingComplete: true,
			want:            plan{attach: []ArtifactRef{api, worker}},
		},
		{
			name:            "skips already labeled and detaches stale",
			running:         []ArtifactRef{api, worker},
			labeled:         []ArtifactRef{api, old},
			listingComplete: true,
			want:            plan{attach: []ArtifactRef{worker}, detach: []ArtifactRef{old}, alreadyLabeled: 1},
		},
		{
			name:            "incomplete listing attaches all running and detaches known stale",
			running:         []ArtifactRef{api, worker},
			labeled:         []ArtifactRef{api, old},
			listingComplete: false,
			want:            plan{attach: []ArtifactRef{api, worker}, detach: []ArtifactRef{old}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := tt.want
			want.labelName = "running-prod"
			got := planChanges("running-prod", tt.running, tt.labeled, tt.listingComplete)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("planChanges() = %+v, want %+v", got, want)
			}
		})
	}
}

func TestReconcile(t *testing.T) {
	api := ArtifactRef{Project: "backend", Repository: "api", Digest: digA}
	worker := ArtifactRef{Project: "backend", Repository: "worker", Digest: digB}
	old := ArtifactRef{Project: "backend", Repository: "old", Digest: digB}

	t.Run("aborts on zero images without touching harbor", func(t *testing.T) {
		f := &fakeHarbor{labelID: 7}
		if err := Reconcile(context.Background(), f, nil, "running-prod", false); err == nil {
			t.Fatal("expected error on zero running images")
		}
		if f.ensuredName != "" || f.added != nil || f.removed != nil {
			t.Errorf("harbor was touched despite guard: %+v", f)
		}
	})

	t.Run("ensures label, adds missing, detaches stale", func(t *testing.T) {
		f := &fakeHarbor{labelID: 7, labeled: []ArtifactRef{api, old}}
		if err := Reconcile(context.Background(), f, []ArtifactRef{api, worker}, "running-prod", false); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		if f.ensuredName != "running-prod" {
			t.Errorf("ensuredName = %q, want running-prod", f.ensuredName)
		}
		if !reflect.DeepEqual(f.added, []ArtifactRef{worker}) || !reflect.DeepEqual(f.removed, []ArtifactRef{old}) {
			t.Errorf("added=%v removed=%v, want added=[%v] removed=[%v]", f.added, f.removed, worker, old)
		}
	})

	t.Run("continues past add failure and returns aggregate error", func(t *testing.T) {
		f := &fakeHarbor{
			labelID: 7,
			failAdd: map[string]error{api.String(): errors.New("boom")},
		}
		if err := Reconcile(context.Background(), f, []ArtifactRef{api, worker}, "running-prod", false); err == nil {
			t.Fatal("expected aggregate error")
		}
		if !reflect.DeepEqual(f.added, []ArtifactRef{worker}) {
			t.Errorf("added %v, want [%v]", f.added, worker)
		}
	})

	t.Run("missing artifact skipped only on known proxy-cache project", func(t *testing.T) {
		proxyRef := ArtifactRef{Project: "docker-hub", Repository: "library/alpine", Digest: digA}
		notFound := fmt.Errorf("adding label: %w", ErrArtifactNotFound)

		// proxy-cache project: skipped, no error
		f := &fakeHarbor{
			labelID:       7,
			proxyProjects: map[string]struct{}{"docker-hub": {}},
			failAdd:       map[string]error{proxyRef.String(): notFound},
		}
		if err := Reconcile(context.Background(), f, []ArtifactRef{proxyRef, worker}, "running-prod", false); err != nil {
			t.Fatalf("proxy-cache miss should be skipped, got: %v", err)
		}
		if !reflect.DeepEqual(f.added, []ArtifactRef{worker}) {
			t.Errorf("added %v, want [%v]", f.added, worker)
		}

		// normal project: remains an error
		f = &fakeHarbor{labelID: 7, failAdd: map[string]error{proxyRef.String(): notFound}}
		if err := Reconcile(context.Background(), f, []ArtifactRef{proxyRef}, "running-prod", false); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("normal project 404 = %v, want ErrArtifactNotFound", err)
		}

		// project listing failed: cannot classify, remains an error
		f = &fakeHarbor{
			labelID:          7,
			proxyProjects:    map[string]struct{}{"docker-hub": {}},
			projectsUnlisted: true,
			listErr:          errors.New("listing projects: boom"),
			failAdd:          map[string]error{proxyRef.String(): notFound},
		}
		if err := Reconcile(context.Background(), f, []ArtifactRef{proxyRef}, "running-prod", false); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("unclassified 404 = %v, want ErrArtifactNotFound", err)
		}
	})

	t.Run("dry run performs no writes", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			labelFound bool
			listErr    error
			wantErr    bool
		}{
			{"existing label", true, nil, false},
			{"missing label", false, nil, false},
			{"incomplete listing returns error", true, errors.New("partial"), true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := &fakeHarbor{
					labelID:    7,
					labelFound: tc.labelFound,
					labeled:    []ArtifactRef{api, old},
					listErr:    tc.listErr,
				}
				err := Reconcile(context.Background(), f, []ArtifactRef{api, worker}, "running-prod", true)
				if (err != nil) != tc.wantErr {
					t.Fatalf("err = %v, wantErr = %t", err, tc.wantErr)
				}
				if f.ensuredName != "" || f.added != nil || f.removed != nil {
					t.Errorf("harbor was mutated in dry-run: %+v", f)
				}
			})
		}
	})
}

func TestRun(t *testing.T) {
	ref := ArtifactRef{Project: "backend", Repository: "api", Digest: digA}

	t.Run("labels discovered images", func(t *testing.T) {
		f := &fakeHarbor{labelID: 7}
		if err := Run(context.Background(), "in-use-prod", false, &fakeDiscovery{images: []ArtifactRef{ref}}, f); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if f.ensuredName != "in-use-prod" || !reflect.DeepEqual(f.added, []ArtifactRef{ref}) {
			t.Errorf("ensured=%q added=%v", f.ensuredName, f.added)
		}
	})

	t.Run("propagates discovery error without touching harbor", func(t *testing.T) {
		f := &fakeHarbor{labelID: 7}
		if err := Run(context.Background(), "in-use-prod", false, &fakeDiscovery{err: errors.New("api down")}, f); err == nil {
			t.Fatal("expected discovery error")
		}
		if f.ensuredName != "" || f.added != nil || f.removed != nil {
			t.Errorf("harbor was touched despite discovery error: %+v", f)
		}
	})
}
