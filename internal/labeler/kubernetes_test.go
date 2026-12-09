package labeler

import (
	"context"
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

type ctr struct {
	name      string
	specImage string
	imageID   string
}

func makePod(name, ns string, phase corev1.PodPhase, containers, initContainers []ctr) *corev1.Pod {
	split := func(cs []ctr) ([]corev1.Container, []corev1.ContainerStatus) {
		specs := make([]corev1.Container, 0, len(cs))
		statuses := make([]corev1.ContainerStatus, 0, len(cs))
		for _, c := range cs {
			if c.specImage != "" {
				specs = append(specs, corev1.Container{Name: c.name, Image: c.specImage})
			}
			statuses = append(statuses, corev1.ContainerStatus{Name: c.name, ImageID: c.imageID})
		}
		return specs, statuses
	}
	specs, statuses := split(containers)
	initSpecs, initStatuses := split(initContainers)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       corev1.PodSpec{Containers: specs, InitContainers: initSpecs},
		Status: corev1.PodStatus{
			Phase:                 phase,
			ContainerStatuses:     statuses,
			InitContainerStatuses: initStatuses,
		},
	}
}

func TestSpecRepoPath(t *testing.T) {
	tests := []struct {
		name     string
		image    string
		host     string
		wantPath string
		wantOK   bool
	}{
		{"tagged image", "harbor.example.com/backend/api:v1", "harbor.example.com", "backend/api", true},
		{"digest pinned", "harbor.example.com/backend/api@" + digA, "harbor.example.com", "backend/api", true},
		{"nested repo", "harbor.example.com/team/sub/app:v2", "harbor.example.com", "team/sub/app", true},
		{"host with port without tag", "harbor.example.com:30002/proj/app", "harbor.example.com:30002", "proj/app", true},
		{"host with port and tag", "harbor.example.com:30002/proj/app:v2", "harbor.example.com:30002", "proj/app", true},
		{"foreign host", "docker.io/library/nginx:latest", "harbor.example.com", "", false},
		{"port mismatch", "harbor.example.com/proj/app:v1", "harbor.example.com:30002", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := specRepoPath(tt.image, tt.host)
			if ok != tt.wantOK || got != tt.wantPath {
				t.Errorf("specRepoPath(%q, %q) = (%q, %t), want (%q, %t)", tt.image, tt.host, got, ok, tt.wantPath, tt.wantOK)
			}
		})
	}
}

func TestRunningImages(t *testing.T) {
	tests := []struct {
		name   string
		pods   []*corev1.Pod
		phases []corev1.PodPhase
		want   []ArtifactRef
	}{
		{
			name: "filters host, strips scheme, deduplicates, includes init containers, sorts",
			pods: []*corev1.Pod{
				makePod("a", "ns1", corev1.PodRunning, []ctr{
					{imageID: "docker.io/library/nginx@" + digA},
					{imageID: "harbor.example.com/z/app@" + digB},
					{imageID: "docker-pullable://harbor.example.com/team/sub/app@" + digA},
					{imageID: ""},
					{imageID: "harbor.example.com/no-project@" + digA},
					{imageID: "harbor.example.com/backend/api:v1"},
				}, []ctr{
					{imageID: "harbor.example.com/backend/migrate@" + digA},
				}),
				makePod("b", "ns2", corev1.PodRunning, []ctr{
					{imageID: "harbor.example.com/team/sub/app@" + digA},
				}, nil),
			},
			want: []ArtifactRef{
				{Project: "backend", Repository: "migrate", Digest: digA},
				{Project: "team", Repository: "sub/app", Digest: digA},
				{Project: "z", Repository: "app", Digest: digB},
			},
		},
		{
			name: "phase filter keeps listed phases and drops others including init containers",
			pods: []*corev1.Pod{
				makePod("run", "default", corev1.PodRunning, []ctr{{imageID: "harbor.example.com/backend/api@" + digA}}, nil),
				makePod("done", "default", corev1.PodSucceeded, []ctr{{imageID: "harbor.example.com/batch/job@" + digB}}, nil),
				makePod("pend", "default", corev1.PodPending, nil, []ctr{{imageID: "harbor.example.com/pending/setup@" + digA}}),
			},
			phases: []corev1.PodPhase{corev1.PodRunning, corev1.PodSucceeded},
			want: []ArtifactRef{
				{Project: "backend", Repository: "api", Digest: digA},
				{Project: "batch", Repository: "job", Digest: digB},
			},
		},
		{
			name: "containerd dedup attributes digest to both spec and imageID repos",
			pods: []*corev1.Pod{
				makePod("a", "default", corev1.PodRunning, []ctr{
					{name: "app", specImage: "harbor.example.com/mds-stg/app:v1", imageID: "harbor.example.com/mds-qa/app@" + digA},
					{name: "same", specImage: "harbor.example.com/backend/api:v1", imageID: "harbor.example.com/backend/api@" + digB},
					{name: "foreign-id", specImage: "harbor.example.com/mirror/app:v1", imageID: "docker.io/library/app@" + digA},
					{name: "pinned", specImage: "harbor.example.com/backend/api@" + digA, imageID: "harbor.example.com/backend/api@" + digB},
					{name: "bad-spec", specImage: "harbor.example.com/only-repo:v1", imageID: "harbor.example.com/backend/api@" + digB},
					{name: "not-started", specImage: "harbor.example.com/mds-stg/never:v1", imageID: ""},
				}, []ctr{
					{name: "migrate", specImage: "harbor.example.com/mds-stg/migrate:v1", imageID: "harbor.example.com/mds-qa/migrate@" + digA},
				}),
			},
			want: []ArtifactRef{
				{Project: "backend", Repository: "api", Digest: digB},
				{Project: "mds-qa", Repository: "app", Digest: digA},
				{Project: "mds-qa", Repository: "migrate", Digest: digA},
				{Project: "mds-stg", Repository: "app", Digest: digA},
				{Project: "mds-stg", Repository: "migrate", Digest: digA},
				{Project: "mirror", Repository: "app", Digest: digA},
			},
		},
		{
			name: "empty cluster returns nil",
			pods: nil,
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := make([]runtime.Object, len(tt.pods))
			for i, p := range tt.pods {
				objs[i] = p
			}
			got, err := NewKubeDiscovery(fake.NewSimpleClientset(objs...), "harbor.example.com", tt.phases).RunningImages(context.Background())
			if err != nil {
				t.Fatalf("RunningImages: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRunningImagesPagination(t *testing.T) {
	t.Run("follows continue tokens across pages", func(t *testing.T) {
		client := fake.NewSimpleClientset()
		calls := 0
		client.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			calls++
			opts := action.(k8stesting.ListActionImpl).GetListOptions()
			if opts.Limit != podPageSize {
				t.Errorf("limit = %d, want %d", opts.Limit, podPageSize)
			}
			switch opts.Continue {
			case "":
				return true, &corev1.PodList{
					ListMeta: metav1.ListMeta{Continue: "next"},
					Items:    []corev1.Pod{*makePod("first", "default", corev1.PodRunning, []ctr{{imageID: "harbor.example.com/backend/api@" + digA}}, nil)},
				}, nil
			case "next":
				return true, &corev1.PodList{
					Items: []corev1.Pod{*makePod("second", "default", corev1.PodRunning, []ctr{{imageID: "harbor.example.com/frontend/web@" + digB}}, nil)},
				}, nil
			default:
				t.Fatalf("unexpected continue token %q", opts.Continue)
				return true, nil, nil
			}
		})

		got, err := NewKubeDiscovery(client, "harbor.example.com", nil).RunningImages(context.Background())
		if err != nil {
			t.Fatalf("RunningImages: %v", err)
		}
		want := []ArtifactRef{
			{Project: "backend", Repository: "api", Digest: digA},
			{Project: "frontend", Repository: "web", Digest: digB},
		}
		if !reflect.DeepEqual(got, want) || calls != 2 {
			t.Errorf("got (%v, calls=%d), want (%v, calls=2)", got, calls, want)
		}
	})

	t.Run("discards partial pages on failure", func(t *testing.T) {
		client := fake.NewSimpleClientset()
		client.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			if action.(k8stesting.ListActionImpl).GetListOptions().Continue == "" {
				return true, &corev1.PodList{
					ListMeta: metav1.ListMeta{Continue: "next"},
					Items:    []corev1.Pod{*makePod("first", "default", corev1.PodRunning, []ctr{{imageID: "harbor.example.com/backend/api@" + digA}}, nil)},
				}, nil
			}
			return true, nil, errors.New("second page failed")
		})

		got, err := NewKubeDiscovery(client, "harbor.example.com", nil).RunningImages(context.Background())
		if err == nil || got != nil {
			t.Errorf("got (%v, %v), want (nil, error)", got, err)
		}
	})
}
