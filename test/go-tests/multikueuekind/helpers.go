package multikueuekind

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	pipelinev1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"knative.dev/pkg/apis"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	"sigs.k8s.io/yaml"
)

const (
	smokeKustomizationRelPath        = "dependencies/multicluster-local/smoke"
	smokeReleaseKustomizationRelPath = "dependencies/multicluster-local/smoke-release"
	tektonKueueConfigMapName         = "tekton-kueue-config"
	tektonKueueConfigMapNamespace    = "tekton-pipelines"
	// Cap each diagnostic API call so a hung cluster cannot block Eventually
	// failure reporting (and DeferCleanup) indefinitely.
	smokeDiagAPITimeout = 5 * time.Second
)

// assertHubTektonKueueOverrideFalse fails if Hub tekton-kueue-config has
// multiKueueOverride enabled (would force all PipelineRuns onto MultiKueue).
func assertHubTektonKueueOverrideFalse(ctx context.Context) error {
	cm := &corev1.ConfigMap{}
	if err := hubClient.Get(ctx, types.NamespacedName{
		Namespace: tektonKueueConfigMapNamespace,
		Name:      tektonKueueConfigMapName,
	}, cm); err != nil {
		return fmt.Errorf("get %s/%s: %w", tektonKueueConfigMapNamespace, tektonKueueConfigMapName, err)
	}
	raw, ok := cm.Data["config.yaml"]
	if !ok || raw == "" {
		return fmt.Errorf("%s/%s missing data.config.yaml", tektonKueueConfigMapNamespace, tektonKueueConfigMapName)
	}
	var parsed struct {
		MultiKueueOverride *bool `json:"multiKueueOverride"`
	}
	if err := yaml.Unmarshal([]byte(raw), &parsed); err != nil {
		return fmt.Errorf("parse %s config.yaml: %w", tektonKueueConfigMapName, err)
	}
	if parsed.MultiKueueOverride == nil {
		return fmt.Errorf("%s config.yaml missing multiKueueOverride", tektonKueueConfigMapName)
	}
	if *parsed.MultiKueueOverride {
		return fmt.Errorf("%s multiKueueOverride is true; release PipelineRuns would be forced to spokes", tektonKueueConfigMapName)
	}
	return nil
}

func findRepoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for {
		candidate := filepath.Join(dir, smokeKustomizationRelPath, "kustomization.yaml")
		if _, statErr := os.Stat(candidate); statErr == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not find %s starting from %s", smokeKustomizationRelPath, wd)
		}
		dir = parent
	}
}

func sleepSeconds() string {
	return envOrDefault("MULTIKUEUE_SLEEP_SECONDS", defaultSleepSeconds)
}

// loadSmokePipelineRun builds the shared kustomize fixture and sets sleep-seconds for CI/local smoke.
func loadSmokePipelineRun() (*pipelinev1.PipelineRun, error) {
	return loadSmokePipelineRunFrom(smokeKustomizationRelPath, "multikueue-smoke-")
}

// loadReleaseSmokePipelineRun builds the release fixture (service=release) for hub-local placement.
func loadReleaseSmokePipelineRun() (*pipelinev1.PipelineRun, error) {
	pr, err := loadSmokePipelineRunFrom(smokeReleaseKustomizationRelPath, "multikueue-smoke-release-")
	if err != nil {
		return nil, err
	}
	if pr.Labels == nil {
		pr.Labels = map[string]string{}
	}
	pr.Labels[appstudioServiceLabel] = appstudioServiceRelease
	return pr, nil
}

func loadSmokePipelineRunFrom(relPath, generateName string) (*pipelinev1.PipelineRun, error) {
	root, err := findRepoRoot()
	if err != nil {
		return nil, err
	}
	raw, err := buildSmokeKustomization(filepath.Join(root, relPath))
	if err != nil {
		return nil, err
	}
	doc, err := pipelineRunYAMLDoc(raw, relPath)
	if err != nil {
		return nil, err
	}
	pr := &pipelinev1.PipelineRun{}
	if err := yaml.Unmarshal(doc, pr); err != nil {
		return nil, fmt.Errorf("unmarshal smoke PipelineRun from %s: %w", relPath, err)
	}
	// Fixture uses a fixed name for kustomize; use generateName for unique Creates.
	pr.Name = ""
	pr.GenerateName = generateName
	// Admission owns managedBy; never pre-populate it in the client object.
	pr.Spec.ManagedBy = nil
	setParam(pr, "sleep-seconds", sleepSeconds())
	if pr.Namespace == "" {
		pr.Namespace = smokeNamespace
	}
	return pr, nil
}

// workloadForPipelineRun returns the hub Workload owned by or named for the PipelineRun, if any.
func workloadForPipelineRun(list *kueuev1beta2.WorkloadList, pipelineRunName string) *kueuev1beta2.Workload {
	for i := range list.Items {
		wl := &list.Items[i]
		for _, or := range wl.OwnerReferences {
			if or.Kind == "PipelineRun" && or.Name == pipelineRunName {
				return wl
			}
		}
		if strings.HasPrefix(wl.Name, pipelineRunName) {
			return wl
		}
	}
	return nil
}

func buildSmokeKustomization(dir string) ([]byte, error) {
	cmd := exec.Command("kustomize", "build", dir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("kustomize build %s: %w: %s", dir, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func pipelineRunYAMLDoc(raw []byte, source string) ([]byte, error) {
	parts := strings.Split(string(raw), "\n---")
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" || !strings.Contains(trimmed, "kind: PipelineRun") {
			continue
		}
		if strings.HasPrefix(trimmed, "---") {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "---"))
		}
		return []byte(trimmed), nil
	}
	return nil, fmt.Errorf("no PipelineRun document in %s", source)
}

func setParam(pr *pipelinev1.PipelineRun, name, value string) {
	for i := range pr.Spec.Params {
		if pr.Spec.Params[i].Name == name {
			pr.Spec.Params[i].Value = pipelinev1.ParamValue{
				Type:      pipelinev1.ParamTypeString,
				StringVal: value,
			}
			return
		}
	}
	pr.Spec.Params = append(pr.Spec.Params, pipelinev1.Param{
		Name: name,
		Value: pipelinev1.ParamValue{
			Type:      pipelinev1.ParamTypeString,
			StringVal: value,
		},
	})
}

func conditionIsTrue(conditions []metav1.Condition, typ string) bool {
	cond := apimeta.FindStatusCondition(conditions, typ)
	return cond != nil && cond.Status == metav1.ConditionTrue
}

func pipelineRunSucceeded(pr *pipelinev1.PipelineRun) bool {
	cond := pr.Status.GetCondition(apis.ConditionSucceeded)
	return cond != nil && cond.IsTrue()
}

func pipelineRunFailed(pr *pipelinev1.PipelineRun) bool {
	cond := pr.Status.GetCondition(apis.ConditionSucceeded)
	return cond != nil && cond.IsFalse()
}

// deletePipelineRun removes the named PipelineRun in multikueue-smoke (IgnoreNotFound).
// Does not tear down Kind clusters or the multikueue-smoke namespace (KFLUXVNGD-1596).
func deletePipelineRun(ctx context.Context, name string) error {
	return deletePipelineRunIn(ctx, smokeNamespace, name)
}

// deletePipelineRunIn removes the named PipelineRun in namespace (IgnoreNotFound).
func deletePipelineRunIn(ctx context.Context, namespace, name string) error {
	pr := &pipelinev1.PipelineRun{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
	}
	return crclient.IgnoreNotFound(hubClient.Delete(ctx, pr))
}

// formatSmokeDiagnostics returns last-observed hub/spoke state for Eventually
// failure messages (run name, clusters, Workload/PipelineRun conditions, pod
// counts). Read-only; does not log kubeconfigs, tokens, or Secret data.
// Each API call uses a short deadline so a hung cluster cannot stall failure
// reporting or DeferCleanup.
func formatSmokeDiagnostics(pipelineRunName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "smoke diagnostics for PipelineRun %s/%s (hub context %s, spokes=%d)\n",
		smokeNamespace, pipelineRunName, defaultHubContext, len(spokes))

	got := &pipelinev1.PipelineRun{}
	prCtx, prCancel := context.WithTimeout(context.Background(), smokeDiagAPITimeout)
	defer prCancel()
	if err := hubClient.Get(prCtx, types.NamespacedName{
		Namespace: smokeNamespace,
		Name:      pipelineRunName,
	}, got); err != nil {
		fmt.Fprintf(&b, "  hub PipelineRun get: %v\n", err)
	} else {
		if got.Spec.ManagedBy == nil {
			fmt.Fprintf(&b, "  hub PipelineRun managedBy=<nil>\n")
		} else {
			fmt.Fprintf(&b, "  hub PipelineRun managedBy=%s\n", *got.Spec.ManagedBy)
		}
		for _, c := range got.Status.Conditions {
			fmt.Fprintf(&b, "  hub PipelineRun condition type=%s status=%s reason=%s message=%s\n",
				c.Type, c.Status, c.Reason, c.Message)
		}
	}

	var wlList kueuev1beta2.WorkloadList
	wlCtx, wlCancel := context.WithTimeout(context.Background(), smokeDiagAPITimeout)
	defer wlCancel()
	if err := hubClient.List(wlCtx, &wlList, crclient.InNamespace(smokeNamespace)); err != nil {
		fmt.Fprintf(&b, "  hub Workload list: %v\n", err)
	} else if wl := workloadForPipelineRun(&wlList, pipelineRunName); wl == nil {
		fmt.Fprintf(&b, "  hub Workload: none matched PipelineRun %s (workloads=%d)\n",
			pipelineRunName, len(wlList.Items))
	} else {
		fmt.Fprintf(&b, "  hub Workload/%s\n", wl.Name)
		for _, c := range wl.Status.Conditions {
			fmt.Fprintf(&b, "    condition type=%s status=%s reason=%s message=%s\n",
				c.Type, c.Status, c.Reason, c.Message)
		}
		for _, ac := range wl.Status.AdmissionChecks {
			fmt.Fprintf(&b, "    admissionCheck name=%s state=%s message=%s\n",
				ac.Name, ac.State, ac.Message)
		}
	}

	listOpts := []crclient.ListOption{
		crclient.InNamespace(smokeNamespace),
		crclient.MatchingLabels{"tekton.dev/pipelineRun": pipelineRunName},
	}
	for _, s := range spokes {
		var pods corev1.PodList
		spokeCtx, spokeCancel := context.WithTimeout(context.Background(), smokeDiagAPITimeout)
		err := s.client.List(spokeCtx, &pods, listOpts...)
		spokeCancel()
		if err != nil {
			fmt.Fprintf(&b, "  spoke %s (%s) pods: list error: %v\n", s.name, s.context, err)
			continue
		}
		fmt.Fprintf(&b, "  spoke %s (%s) TaskRun pods=%d\n", s.name, s.context, len(pods.Items))
	}
	var hubPods corev1.PodList
	hubPodsCtx, hubPodsCancel := context.WithTimeout(context.Background(), smokeDiagAPITimeout)
	defer hubPodsCancel()
	if err := hubClient.List(hubPodsCtx, &hubPods, listOpts...); err != nil {
		fmt.Fprintf(&b, "  hub TaskRun pods: list error: %v\n", err)
	} else {
		fmt.Fprintf(&b, "  hub TaskRun pods=%d\n", len(hubPods.Items))
	}
	return b.String()
}
