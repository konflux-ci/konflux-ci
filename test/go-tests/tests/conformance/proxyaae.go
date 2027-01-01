package conformance

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/clients/proxyaae"
	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/clients/tektonresults"
	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/metricsauth"
	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/utils/build"
	pipeline "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
)

const (
	proxyAAENamespace   = "tekton-pipelines"
	proxyAAEServiceName = "proxy-aae"
	// EndpointSlice / container listen on 8080; Service maps 443->8080.
	proxyAAEServicePort = int32(8080)
	proxyAAEReaderSA    = "proxy-aae-reader"

	resultsAPINamespace   = "tekton-pipelines"
	resultsAPIServiceName = "tekton-results-api-service"
	resultsAPIServicePort = int32(8080)
	resultsReaderSA       = "tekton-results-e2e-reader"
	resultsReaderNS       = "tekton-pipelines"
)

// proxyAAEAvailable reports whether hub proxy-aae is deployed (MultiKueue Kind stack).
func proxyAAEAvailable(ctx context.Context, c client.Client) bool {
	dep := &appsv1.Deployment{}
	err := c.Get(ctx, types.NamespacedName{Namespace: proxyAAENamespace, Name: proxyAAEServiceName}, dep)
	return err == nil
}

// requireMulticlusterTaskRunResults is true when CI (or a local Multicluster
// run) sets E2E_REQUIRE_MULTICLUSTER_TASKRUN_RESULTS. When set, missing
// proxy-aae fails the TEST_OUTPUT check instead of falling back to hub Get.
func requireMulticlusterTaskRunResults() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("E2E_REQUIRE_MULTICLUSTER_TASKRUN_RESULTS"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// multiclusterTaskRunSources holds port-forwards and clients for Multicluster
// TaskRun TEST_OUTPUT validation (proxy-aae then Tekton Results).
type multiclusterTaskRunSources struct {
	Proxy    *proxyaae.Client
	Results  build.TaskRunResultsReader
	hubCfg   *rest.Config
	closeFns []func()
}

func (s *multiclusterTaskRunSources) Close() {
	for i := len(s.closeFns) - 1; i >= 0; i-- {
		s.closeFns[i]()
	}
	// Best-effort: drop hub Results reader RBAC created for this suite.
	if s.hubCfg != nil {
		_ = deleteResultsReaderRBAC(context.Background(), s.hubCfg)
	}
}

// startMulticlusterTaskRunSources port-forwards hub proxy-aae and prepares a
// Results reader that resolves hub vs spoke and port-forwards the matching
// tekton-results-api-service. Caller must Close().
func startMulticlusterTaskRunSources(ctx context.Context, hubClient client.Client) (*multiclusterTaskRunSources, error) {
	hubCfg, err := config.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("hub rest config: %w", err)
	}

	out := &multiclusterTaskRunSources{hubCfg: hubCfg}

	proxyToken, err := ensureProxyAAEReaderToken(ctx, hubClient, hubCfg)
	if err != nil {
		return nil, err
	}
	proxyPF, err := metricsauth.StartPortForward(ctx, hubCfg, metricsauth.ServiceRef{
		Namespace: proxyAAENamespace,
		Name:      proxyAAEServiceName,
		Port:      proxyAAEServicePort,
	})
	if err != nil {
		return nil, fmt.Errorf("port-forward proxy-aae: %w", err)
	}
	out.closeFns = append(out.closeFns, proxyPF.Close)
	out.Proxy = proxyaae.NewClient(fmt.Sprintf("https://127.0.0.1:%d", proxyPF.LocalPort()), proxyToken)

	out.Results = &multiclusterResultsReader{
		proxy:  out.Proxy,
		hubCfg: hubCfg,
	}
	return out, nil
}

// multiclusterResultsReader implements build.TaskRunResultsReader.
// It resolves the worker via proxy-aae, port-forwards Results on that cluster
// (hub when not admitted / hub-local), and queries with hub + spoke Result UIDs.
type multiclusterResultsReader struct {
	proxy  *proxyaae.Client
	hubCfg *rest.Config
	// query, when set, replaces port-forward and the Results call. Tests use it
	// to observe which cluster config was selected.
	query resultsQuery
}

// resultsQuery is the Results lookup. Tests set it to avoid a live port-forward.
type resultsQuery func(
	ctx context.Context,
	cfg *rest.Config,
	clusterLabel string,
	pr *pipeline.PipelineRun,
	pipelineTaskName string,
	uids []string,
) ([]pipeline.TaskRunResult, error)

type resultsTarget struct {
	cfg          *rest.Config
	clusterLabel string
	uids         []string
}

// loadSpokeRestConfig is restConfigForSpoke. Tests replace it to avoid a live kubeconfig.
var loadSpokeRestConfig = restConfigForSpoke

func (m *multiclusterResultsReader) ResultsForPipelineTask(ctx context.Context, pr *pipeline.PipelineRun, pipelineTaskName string) ([]pipeline.TaskRunResult, error) {
	target, err := m.resultsTarget(ctx, pr)
	if err != nil {
		return nil, err
	}
	if m.query != nil {
		return m.query(ctx, target.cfg, target.clusterLabel, pr, pipelineTaskName, target.uids)
	}
	return queryResultsOnCluster(ctx, target.cfg, target.clusterLabel, pr, pipelineTaskName, target.uids)
}

func (m *multiclusterResultsReader) resultsTarget(
	ctx context.Context, pr *pipeline.PipelineRun,
) (resultsTarget, error) {
	spokeUID := ""
	if list, _, err := m.proxy.ListTaskRuns(ctx, pr.Namespace, pr.Name); err == nil {
		spokeUID = proxyaae.SpokePipelineRunUID(list)
	}

	resolve, code, resolveErr := m.proxy.ResolveWorkerCluster(ctx, pr.Namespace, pr.Name)
	worker := ""
	if resolveErr == nil && code == http.StatusOK {
		worker = resolve.WorkerClusterName()
	}

	cfg := m.hubCfg
	clusterLabel := "hub"
	if worker != "" {
		spokeCfg, err := loadSpokeRestConfig(worker)
		if err != nil {
			return resultsTarget{}, fmt.Errorf("spoke %q rest config: %w", worker, err)
		}
		cfg = spokeCfg
		clusterLabel = worker
	}

	uids := []string{string(pr.UID)}
	if spokeUID != "" {
		uids = append(uids, spokeUID)
	}
	return resultsTarget{cfg: cfg, clusterLabel: clusterLabel, uids: uids}, nil
}

func queryResultsOnCluster(
	ctx context.Context,
	cfg *rest.Config,
	clusterLabel string,
	pr *pipeline.PipelineRun,
	pipelineTaskName string,
	uids []string,
) ([]pipeline.TaskRunResult, error) {
	token, err := ensureResultsReaderToken(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("results token on %s: %w", clusterLabel, err)
	}
	pf, err := metricsauth.StartPortForward(ctx, cfg, metricsauth.ServiceRef{
		Namespace: resultsAPINamespace,
		Name:      resultsAPIServiceName,
		Port:      resultsAPIServicePort,
	})
	if err != nil {
		return nil, fmt.Errorf("port-forward results on %s: %w", clusterLabel, err)
	}
	defer pf.Close()

	resClient := tektonresults.NewClient(fmt.Sprintf("https://127.0.0.1:%d", pf.LocalPort()), token)
	return resClient.ResultsForPipelineTask(ctx, pr.Namespace, pr.Name, pipelineTaskName, build.ChildTaskRunName(pr, pipelineTaskName), uids...)
}

func restConfigForSpoke(spokeName string) (*rest.Config, error) {
	// Kind admin context only. The multikueue-sa worker kubeconfig cannot list
	// EndpointSlices, port-forward, or mint a Results reader.
	for _, ctxName := range []string{"kind-" + spokeName, spokeName} {
		cfg, err := restConfigForContext(ctxName)
		if err == nil && cfg != nil && cfg.Host != "" {
			return cfg, nil
		}
	}
	return nil, fmt.Errorf("spoke %q Results access requires an explicit kubeconfig context "+
		"with EndpointSlice, pod port-forward, and Results reader setup permissions", spokeName)
}

func restConfigForContext(contextName string) (*rest.Config, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := &clientcmd.ConfigOverrides{CurrentContext: contextName}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
}

func ensureProxyAAEReaderToken(ctx context.Context, c client.Client, hubCfg *rest.Config) (string, error) {
	ns := "default"
	if err := ensureNamespace(ctx, c, ns); err != nil {
		return "", err
	}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: proxyAAEReaderSA, Namespace: ns}}
	if err := c.Get(ctx, client.ObjectKeyFromObject(sa), sa); apierrors.IsNotFound(err) {
		if err := c.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", err
		}
	} else if err != nil {
		return "", err
	}

	// Hub SubjectAccessReview for proxy-aae needs the caller allowed on the
	// PipelineRun namespace under test; cluster-wide get/list covers any tenant.
	cr := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: proxyAAEReaderSA},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{"tekton.dev"},
			Resources: []string{"pipelineruns", "taskruns"},
			Verbs:     []string{"get", "list", "watch"},
		}},
	}
	if err := upsertClusterRole(ctx, c, cr); err != nil {
		return "", err
	}
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: proxyAAEReaderSA},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: proxyAAEReaderSA},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: proxyAAEReaderSA, Namespace: ns}},
	}
	if err := upsertClusterRoleBinding(ctx, c, crb); err != nil {
		return "", err
	}

	return createSAToken(ctx, hubCfg, ns, proxyAAEReaderSA)
}

func ensureResultsReaderToken(ctx context.Context, cfg *rest.Config) (string, error) {
	// Mint a dedicated reader SA. A bearer token already on cfg is not Results
	// access: the multikueue-sa token cannot read Results.
	token, err := mintResultsReaderToken(ctx, cfg)
	if err != nil {
		return "", fmt.Errorf("mint results reader token: %w", err)
	}
	return token, nil
}

func mintResultsReaderToken(ctx context.Context, cfg *rest.Config) (string, error) {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return "", err
	}
	_, err = cs.CoreV1().Namespaces().Get(ctx, resultsReaderNS, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: resultsReaderNS}}, metav1.CreateOptions{})
	}
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return "", err
	}
	_, err = cs.CoreV1().ServiceAccounts(resultsReaderNS).Get(ctx, resultsReaderSA, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = cs.CoreV1().ServiceAccounts(resultsReaderNS).Create(ctx, &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: resultsReaderSA, Namespace: resultsReaderNS},
		}, metav1.CreateOptions{})
	}
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return "", err
	}
	// Narrow Results reads only (same verbs as konflux-viewer) — not cluster-admin.
	cr := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: resultsReaderSA},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{"results.tekton.dev"},
			Resources: []string{"results", "records", "logs"},
			Verbs:     []string{"get", "list"},
		}},
	}
	if err := upsertTypedClusterRole(ctx, cs, cr); err != nil {
		return "", err
	}
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: resultsReaderSA},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: resultsReaderSA},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: resultsReaderSA, Namespace: resultsReaderNS}},
	}
	if err := upsertTypedClusterRoleBinding(ctx, cs, crb); err != nil {
		return "", err
	}
	return createSAToken(ctx, cfg, resultsReaderNS, resultsReaderSA)
}

// deleteResultsReaderRBAC removes the test Results reader SA and RBAC (best-effort).
func deleteResultsReaderRBAC(ctx context.Context, cfg *rest.Config) error {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	_ = cs.RbacV1().ClusterRoleBindings().Delete(ctx, resultsReaderSA, metav1.DeleteOptions{})
	_ = cs.RbacV1().ClusterRoles().Delete(ctx, resultsReaderSA, metav1.DeleteOptions{})
	_ = cs.CoreV1().ServiceAccounts(resultsReaderNS).Delete(ctx, resultsReaderSA, metav1.DeleteOptions{})
	return nil
}

func upsertTypedClusterRole(ctx context.Context, cs kubernetes.Interface, cr *rbacv1.ClusterRole) error {
	existing, err := cs.RbacV1().ClusterRoles().Get(ctx, cr.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = cs.RbacV1().ClusterRoles().Create(ctx, cr, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	existing.Rules = cr.Rules
	_, err = cs.RbacV1().ClusterRoles().Update(ctx, existing, metav1.UpdateOptions{})
	return err
}

func upsertTypedClusterRoleBinding(ctx context.Context, cs kubernetes.Interface, crb *rbacv1.ClusterRoleBinding) error {
	existing, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, crb.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = cs.RbacV1().ClusterRoleBindings().Create(ctx, crb, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	// RoleRef is immutable; replace if a prior run bound cluster-admin.
	if existing.RoleRef != crb.RoleRef {
		if err := cs.RbacV1().ClusterRoleBindings().Delete(ctx, crb.Name, metav1.DeleteOptions{}); err != nil {
			return err
		}
		_, err = cs.RbacV1().ClusterRoleBindings().Create(ctx, crb, metav1.CreateOptions{})
		return err
	}
	existing.Subjects = crb.Subjects
	_, err = cs.RbacV1().ClusterRoleBindings().Update(ctx, existing, metav1.UpdateOptions{})
	return err
}

func createSAToken(ctx context.Context, cfg *rest.Config, namespace, saName string) (string, error) {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return "", err
	}
	exp := int64(3600)
	tr, err := cs.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, saName, &authv1.TokenRequest{
		Spec: authv1.TokenRequestSpec{ExpirationSeconds: &exp},
	}, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("create token for %s/%s: %w", namespace, saName, err)
	}
	if tr.Status.Token == "" {
		return "", fmt.Errorf("empty token for %s/%s", namespace, saName)
	}
	return tr.Status.Token, nil
}

func ensureNamespace(ctx context.Context, c client.Client, name string) error {
	ns := &corev1.Namespace{}
	err := c.Get(ctx, types.NamespacedName{Name: name}, ns)
	if apierrors.IsNotFound(err) {
		return c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	}
	return err
}

func upsertClusterRole(ctx context.Context, c client.Client, cr *rbacv1.ClusterRole) error {
	existing := &rbacv1.ClusterRole{}
	err := c.Get(ctx, client.ObjectKeyFromObject(cr), existing)
	if apierrors.IsNotFound(err) {
		return c.Create(ctx, cr)
	}
	if err != nil {
		return err
	}
	existing.Rules = cr.Rules
	return c.Update(ctx, existing)
}

func upsertClusterRoleBinding(ctx context.Context, c client.Client, crb *rbacv1.ClusterRoleBinding) error {
	existing := &rbacv1.ClusterRoleBinding{}
	err := c.Get(ctx, client.ObjectKeyFromObject(crb), existing)
	if apierrors.IsNotFound(err) {
		return c.Create(ctx, crb)
	}
	if err != nil {
		return err
	}
	if existing.RoleRef != crb.RoleRef {
		if err := c.Delete(ctx, existing); err != nil {
			return err
		}
		return c.Create(ctx, crb)
	}
	existing.Subjects = crb.Subjects
	return c.Update(ctx, existing)
}
