//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	podNamespace     = "harbor-labeler-e2e"
	cronjobNamespace = "harbor-labeler-system"
	cronjobName      = "harbor-labeler"
)

type e2eConfig struct {
	HarborURL      string
	RegistryHost   string
	HarborUsername string
	HarborPassword string
	ClusterName    string
	LabelerBin     string
}

func loadE2EConfig(t *testing.T) e2eConfig {
	t.Helper()
	vars := []string{"HARBOR_URL", "HARBOR_USERNAME", "HARBOR_PASSWORD", "CLUSTER_NAME", "LABELER_BIN"}
	vals := make(map[string]string, len(vars))
	var present, missing []string
	for _, k := range vars {
		vals[k] = os.Getenv(k)
		if vals[k] == "" {
			missing = append(missing, k)
		} else {
			present = append(present, k)
		}
	}
	if len(present) == 0 {
		t.Skip("e2e env not set; run via ./e2e/run.sh")
	}
	if len(missing) > 0 {
		t.Fatalf("partial e2e env: set=%v missing=%v", present, missing)
	}
	u, err := url.Parse(vals["HARBOR_URL"])
	if err != nil || u.Scheme == "" || u.Host == "" {
		t.Fatalf("HARBOR_URL %q is not a valid URL", vals["HARBOR_URL"])
	}
	return e2eConfig{
		HarborURL:      strings.TrimSuffix(vals["HARBOR_URL"], "/"),
		RegistryHost:   u.Host,
		HarborUsername: vals["HARBOR_USERNAME"],
		HarborPassword: vals["HARBOR_PASSWORD"],
		ClusterName:    vals["CLUSTER_NAME"],
		LabelerBin:     vals["LABELER_BIN"],
	}
}

type artifact struct {
	Digest string `json:"digest"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func harborArtifacts(t *testing.T, cfg e2eConfig, repo string) []artifact {
	t.Helper()
	endpoint := fmt.Sprintf("%s/api/v2.0/projects/e2e/repositories/%s/artifacts?with_label=true",
		cfg.HarborURL, url.PathEscape(repo))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatalf("building harbor request: %v", err)
	}
	req.SetBasicAuth(cfg.HarborUsername, cfg.HarborPassword)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("querying harbor artifacts for %s: %v", repo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("harbor artifacts for %s: status %d", repo, resp.StatusCode)
	}
	var artifacts []artifact
	if err := json.NewDecoder(resp.Body).Decode(&artifacts); err != nil {
		t.Fatalf("decoding harbor artifacts for %s: %v", repo, err)
	}
	return artifacts
}

func pollHasLabel(t *testing.T, cfg e2eConfig, repo, digest, labelName string, want bool) bool {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := false
		for _, a := range harborArtifacts(t, cfg, repo) {
			if a.Digest != digest {
				continue
			}
			for _, l := range a.Labels {
				if l.Name == labelName {
					got = true
				}
			}
		}
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(2 * time.Second)
	}
}

func runLabeler(t *testing.T, cfg e2eConfig) (int, string) {
	t.Helper()
	cmd := exec.Command(cfg.LabelerBin)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("running labeler: %v\noutput:\n%s", err, out)
		}
		return exitErr.ExitCode(), string(out)
	}
	return 0, string(out)
}

func imageDigest(t *testing.T, imageID string) string {
	t.Helper()
	_, digest, ok := strings.Cut(imageID, "@")
	if !ok {
		t.Fatalf("imageID %q has no digest", imageID)
	}
	return digest
}

func makePod(name, image string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:    "app",
				Image:   image,
				Command: []string{"sleep", "3600"},
			}},
			RestartPolicy: corev1.RestartPolicyNever,
		},
	}
}

func waitPodRunningWithImageID(ctx context.Context, client kubernetes.Interface, name string) (string, error) {
	var imageID string
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			pod, err := client.CoreV1().Pods(podNamespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			if pod.Status.Phase != corev1.PodRunning || len(pod.Status.ContainerStatuses) == 0 {
				return false, nil
			}
			imageID = pod.Status.ContainerStatuses[0].ImageID
			return imageID != "", nil
		})
	return imageID, err
}

func deletePodAndWaitGone(ctx context.Context, client kubernetes.Interface, name string) error {
	zero := int64(0)
	err := client.CoreV1().Pods(podNamespace).Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: &zero})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true,
		func(ctx context.Context) (bool, error) {
			_, err := client.CoreV1().Pods(podNamespace).Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		})
}

func runJobFromCron(ctx context.Context, t *testing.T, client kubernetes.Interface, jobName string) string {
	t.Helper()
	cron, err := client.BatchV1().CronJobs(cronjobNamespace).Get(ctx, cronjobName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("fetching cronjob %s/%s: %v", cronjobNamespace, cronjobName, err)
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: jobName, Labels: cron.Spec.JobTemplate.Labels},
		Spec:       cron.Spec.JobTemplate.Spec,
	}
	if _, err := client.BatchV1().Jobs(cronjobNamespace).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating job %s: %v", jobName, err)
	}
	t.Cleanup(func() {
		propagation := metav1.DeletePropagationBackground
		_ = client.BatchV1().Jobs(cronjobNamespace).Delete(context.Background(), jobName, metav1.DeleteOptions{
			PropagationPolicy: &propagation,
		})
	})

	jobLogs := func() string {
		pods, err := client.CoreV1().Pods(cronjobNamespace).List(ctx, metav1.ListOptions{
			LabelSelector: "job-name=" + jobName,
		})
		if err != nil || len(pods.Items) == 0 {
			return fmt.Sprintf("(no logs: err=%v pods=%d)", err, len(pods.Items))
		}
		var sb strings.Builder
		for _, p := range pods.Items {
			raw, err := client.CoreV1().Pods(cronjobNamespace).GetLogs(p.Name, &corev1.PodLogOptions{}).Do(ctx).Raw()
			if err != nil {
				fmt.Fprintf(&sb, "--- %s ---\n(logs unavailable: %v)\n", p.Name, err)
				continue
			}
			fmt.Fprintf(&sb, "--- %s ---\n%s", p.Name, raw)
		}
		return sb.String()
	}

	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			j, err := client.BatchV1().Jobs(cronjobNamespace).Get(ctx, jobName, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			for _, c := range j.Status.Conditions {
				if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
					return false, fmt.Errorf("job failed: %s: %s", c.Reason, c.Message)
				}
			}
			return j.Status.Succeeded >= 1, nil
		})
	if err != nil {
		t.Fatalf("waiting for job %s: %v\nlogs:\n%s", jobName, err, jobLogs())
	}
	return jobLogs()
}

func TestReconcileEndToEnd(t *testing.T) {
	cfg := loadE2EConfig(t)
	label := "running-" + cfg.ClusterName
	ctx := context.Background()

	imageA := cfg.RegistryHost + "/e2e/app-a:latest"
	imageB := cfg.RegistryHost + "/e2e/app-b:latest"
	imagePromoted := cfg.RegistryHost + "/e2e/app-promoted:latest"

	restCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{},
	).ClientConfig()
	if err != nil {
		t.Fatalf("loading kubeconfig: %v", err)
	}
	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		t.Fatalf("building clientset: %v", err)
	}

	if _, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: podNamespace},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating namespace: %v", err)
	}
	t.Cleanup(func() {
		_ = client.CoreV1().Namespaces().Delete(context.Background(), podNamespace, metav1.DeleteOptions{})
	})

	var digestA, digestB string

	if !t.Run("setup", func(t *testing.T) {
		for name, image := range map[string]string{"pod-a": imageA, "pod-b": imageB} {
			if _, err := client.CoreV1().Pods(podNamespace).Create(ctx, makePod(name, image), metav1.CreateOptions{}); err != nil {
				t.Fatalf("creating %s: %v", name, err)
			}
		}
		idA, err := waitPodRunningWithImageID(ctx, client, "pod-a")
		if err != nil {
			t.Fatalf("waiting for pod-a: %v", err)
		}
		idB, err := waitPodRunningWithImageID(ctx, client, "pod-b")
		if err != nil {
			t.Fatalf("waiting for pod-b: %v", err)
		}
		digestA, digestB = imageDigest(t, idA), imageDigest(t, idB)
	}) {
		t.Fatal("setup failed")
	}

	if !t.Run("attach", func(t *testing.T) {
		exitCode, out := runLabeler(t, cfg)
		t.Logf("labeler output:\n%s", out)
		if exitCode != 0 {
			t.Fatalf("labeler exited %d, want 0", exitCode)
		}
		if !pollHasLabel(t, cfg, "app-a", digestA, label, true) {
			t.Errorf("app-a %s missing label %s", digestA, label)
		}
		if !pollHasLabel(t, cfg, "app-b", digestB, label, true) {
			t.Errorf("app-b %s missing label %s", digestB, label)
		}
	}) {
		t.Fatal("attach failed")
	}

	if !t.Run("detach", func(t *testing.T) {
		if err := deletePodAndWaitGone(ctx, client, "pod-a"); err != nil {
			t.Fatalf("deleting pod-a: %v", err)
		}
		exitCode, out := runLabeler(t, cfg)
		t.Logf("labeler output:\n%s", out)
		if exitCode != 0 {
			t.Fatalf("labeler exited %d, want 0", exitCode)
		}
		if pollHasLabel(t, cfg, "app-a", digestA, label, false) {
			t.Errorf("app-a %s still carries label %s", digestA, label)
		}
		if !pollHasLabel(t, cfg, "app-b", digestB, label, true) {
			t.Errorf("app-b %s lost label %s", digestB, label)
		}
	}) {
		t.Fatal("detach failed")
	}

	if !t.Run("safety guard", func(t *testing.T) {
		if err := deletePodAndWaitGone(ctx, client, "pod-b"); err != nil {
			t.Fatalf("deleting pod-b: %v", err)
		}
		exitCode, out := runLabeler(t, cfg)
		t.Logf("labeler output:\n%s", out)
		if exitCode == 0 {
			t.Fatal("labeler exited 0 with no running images")
		}
		if !pollHasLabel(t, cfg, "app-b", digestB, label, true) {
			t.Errorf("app-b %s lost label %s despite zero-image guard", digestB, label)
		}
	}) {
		t.Fatal("safety guard failed")
	}

	t.Run("chart run", func(t *testing.T) {
		if _, err := client.CoreV1().Pods(podNamespace).Create(ctx, makePod("pod-a", imageA), metav1.CreateOptions{}); err != nil {
			t.Fatalf("recreating pod-a: %v", err)
		}
		t.Cleanup(func() { _ = deletePodAndWaitGone(context.Background(), client, "pod-a") })
		idA, err := waitPodRunningWithImageID(ctx, client, "pod-a")
		if err != nil {
			t.Fatalf("waiting for pod-a: %v", err)
		}
		digestA = imageDigest(t, idA)

		logs := runJobFromCron(ctx, t, client, "e2e-chart-run")
		t.Logf("in-cluster labeler logs:\n%s", logs)
		if !pollHasLabel(t, cfg, "app-a", digestA, label, true) {
			t.Errorf("app-a %s missing label %s after chart run", digestA, label)
		}
		if pollHasLabel(t, cfg, "app-b", digestB, label, false) {
			t.Errorf("app-b %s still carries stale label %s after chart run", digestB, label)
		}
	})

	t.Run("same-digest promotion", func(t *testing.T) {
		if _, err := client.CoreV1().Pods(podNamespace).Create(ctx, makePod("pod-promoted", imagePromoted), metav1.CreateOptions{}); err != nil {
			t.Fatalf("creating pod-promoted: %v", err)
		}
		t.Cleanup(func() { _ = deletePodAndWaitGone(context.Background(), client, "pod-promoted") })
		id, err := waitPodRunningWithImageID(ctx, client, "pod-promoted")
		if err != nil {
			t.Fatalf("waiting for pod-promoted: %v", err)
		}
		digest := imageDigest(t, id)

		exitCode, out := runLabeler(t, cfg)
		t.Logf("labeler output:\n%s", out)
		if exitCode != 0 {
			t.Fatalf("labeler exited %d, want 0", exitCode)
		}
		if !pollHasLabel(t, cfg, "app-promoted", digest, label, true) {
			t.Errorf("app-promoted %s missing label %s", digest, label)
		}
	})
}
