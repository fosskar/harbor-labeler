package labeler

import (
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestLoadConfig(t *testing.T) {
	setDefaults := func(t *testing.T) {
		t.Helper()
		t.Setenv("HARBOR_URL", "https://harbor.example.com")
		t.Setenv("HARBOR_USERNAME", "robot$labeler")
		t.Setenv("HARBOR_PASSWORD", "secret")
		t.Setenv("CLUSTER_NAME", "prod")
		t.Setenv("LABEL_NAME", "")
		t.Setenv("POD_PHASES", "")
		t.Setenv("DRY_RUN", "")
	}

	valid := []struct {
		name  string
		env   map[string]string
		check func(t *testing.T, cfg Config)
	}{
		{
			name: "derives registry host and default label from cluster name",
			check: func(t *testing.T, cfg Config) {
				if cfg.RegistryHost != "harbor.example.com" || cfg.LabelName != "running-prod" || cfg.DryRun || cfg.PodPhases != nil {
					t.Errorf("unexpected defaults: %+v", cfg)
				}
			},
		},
		{
			name: "LABEL_NAME overrides CLUSTER_NAME",
			env:  map[string]string{"LABEL_NAME": "in-use-eu"},
			check: func(t *testing.T, cfg Config) {
				if cfg.LabelName != "in-use-eu" {
					t.Errorf("LabelName = %q, want in-use-eu", cfg.LabelName)
				}
			},
		},
		{
			name: "LABEL_NAME works without CLUSTER_NAME",
			env:  map[string]string{"CLUSTER_NAME": "", "LABEL_NAME": "prod-active"},
			check: func(t *testing.T, cfg Config) {
				if cfg.LabelName != "prod-active" {
					t.Errorf("LabelName = %q, want prod-active", cfg.LabelName)
				}
			},
		},
		{
			name: "registry host keeps explicit port",
			env:  map[string]string{"HARBOR_URL": "https://harbor.example.com:8443"},
			check: func(t *testing.T, cfg Config) {
				if cfg.RegistryHost != "harbor.example.com:8443" {
					t.Errorf("RegistryHost = %q, want harbor.example.com:8443", cfg.RegistryHost)
				}
			},
		},
		{
			name: "dry run accepts true case-insensitively",
			env:  map[string]string{"DRY_RUN": "TRUE"},
			check: func(t *testing.T, cfg Config) {
				if !cfg.DryRun {
					t.Error("DryRun = false, want true")
				}
			},
		},
		{
			name: "pod phases canonicalized and trimmed in order",
			env:  map[string]string{"POD_PHASES": " Running, succeeded "},
			check: func(t *testing.T, cfg Config) {
				want := []corev1.PodPhase{corev1.PodRunning, corev1.PodSucceeded}
				if !reflect.DeepEqual(cfg.PodPhases, want) {
					t.Errorf("PodPhases = %v, want %v", cfg.PodPhases, want)
				}
			},
		},
	}

	for _, tt := range valid {
		t.Run(tt.name, func(t *testing.T) {
			setDefaults(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			cfg, err := LoadConfig()
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			tt.check(t, cfg)
		})
	}

	invalid := []struct {
		name    string
		key     string
		val     string
		wantErr string
	}{
		{"missing HARBOR_URL", "HARBOR_URL", "", "HARBOR_URL"},
		{"missing HARBOR_USERNAME", "HARBOR_USERNAME", "", "HARBOR_USERNAME"},
		{"missing HARBOR_PASSWORD", "HARBOR_PASSWORD", "", "HARBOR_PASSWORD"},
		{"missing CLUSTER_NAME and LABEL_NAME", "CLUSTER_NAME", "", "LABEL_NAME"},
		{"invalid url", "HARBOR_URL", "not-a-url", "HARBOR_URL"},
		{"invalid DRY_RUN", "DRY_RUN", "1", "DRY_RUN"},
		{"unknown pod phase", "POD_PHASES", "Sleeping", "POD_PHASES"},
		{"empty pod phase item", "POD_PHASES", "Running,,Failed", "POD_PHASES"},
	}

	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			setDefaults(t)
			t.Setenv(tt.key, tt.val)
			_, err := LoadConfig()
			if err == nil {
				t.Fatalf("expected error for %s=%q", tt.key, tt.val)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %q does not mention %s", err, tt.wantErr)
			}
		})
	}
}
