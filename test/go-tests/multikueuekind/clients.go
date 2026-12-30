package multikueuekind

import (
	"context"
	"fmt"
	"os"
	"sort"
	"time"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	pipelinev1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

const (
	defaultHubContext   = "kind-konflux-hub"
	smokeNamespace      = "multikueue-smoke"
	admissionCheckName  = "multikueue-spokes"
	defaultSleepSeconds = "30"
	multiKueueManagedBy = "kueue.x-k8s.io/multikueue"
	// Hub-local release path (no MultiKueue AdmissionCheck).
	hubLocalQueueName        = "hub-pipelines-queue"
	hubLocalClusterQueueName = "cluster-hub-pipeline-queue"
	kueueQueueNameLabel      = "kueue.x-k8s.io/queue-name"
	appstudioServiceLabel    = "appstudio.openshift.io/service"
	appstudioServiceRelease  = "release"

	// Mirror operator constants (cannot import operator/internal from this module).
	tenantSyncChildCRName    = "konflux-multikueue-tenant-sync"
	tenantSyncNamespace      = "tenant-sync"
	tenantSyncCronJobName    = "tenant-sync"
	operatorNamespace        = "konflux-operator"
	operatorDeploymentName   = "konflux-operator-controller-manager"
	operatorManagerContainer = "manager"
	tenantSyncContainerName  = "tenantsync"
	// tenantSyncTestNSPrefix + unique suffix per It (avoids rerun races with
	// terminating hub/spoke objects from a prior run).
	tenantSyncTestNSPrefix   = "tenant-sync-smoke-"
	tenantSyncTestLocalQueue = "pipelines-queue"
	// tenantSyncUnmanagedLQ is a spoke-only LocalQueue (no sync ownership
	// markers) used to assert leave-alone during managed LQ GC.
	tenantSyncUnmanagedLQ = "unmanaged-queue"

	// tenantSyncScheduleWait covers activeDeadlineSeconds (300s) + one
	// schedule tick (* * * * *) + margin when waiting on the CronJob.
	tenantSyncScheduleWait = 6 * time.Minute

	// Kind hub manual syncer-service deploy (#10720 PR2).
	syncerServiceNamespace  = "syncer-service"
	syncerServiceDeployment = "workload-controller"
	// syncerServiceAccount is the hub SA bound to ClusterRole workload-controller
	// (release YAML; RBAC tightened in rbac-tighten-patch.yaml).
	syncerServiceAccount = "workload-controller"
	// pipelinesascode.tekton.dev/git-auth-secret — fixture annotation for Kind
	// (full PaC GitHub App is not required; SKIP_SECRETS defaults true).
	pacGitAuthSecretAnnotation = "pipelinesascode.tekton.dev/git-auth-secret"
)

// spokeTarget is one Kind spoke cluster under test.
type spokeTarget struct {
	// name is the Kind cluster / MultiKueueCluster name (e.g. konflux-spoke-1).
	name string
	// context is the kubeconfig context (e.g. kind-konflux-spoke-1).
	context string
	client  crclient.Client
}

var (
	scheme = runtime.NewScheme()

	hubClient crclient.Client
	spokes    []spokeTarget
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(rbacv1.AddToScheme(scheme))
	utilruntime.Must(pipelinev1.AddToScheme(scheme))
	utilruntime.Must(konfluxv1alpha1.AddToScheme(scheme))
	utilruntime.Must(kueuev1beta2.AddToScheme(scheme))
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func clientForContext(contextName string) (crclient.Client, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := &clientcmd.ConfigOverrides{CurrentContext: contextName}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("rest config for context %q: %w", contextName, err)
	}
	c, err := crclient.New(cfg, crclient.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("controller-runtime client for context %q: %w", contextName, err)
	}
	return c, nil
}

// discoverSpokes lists MultiKueueCluster objects on the hub (what deploy registered)
// and builds a client for each matching Kind kubeconfig context (kind-<name>).
func discoverSpokes(hub crclient.Client) ([]spokeTarget, error) {
	var list kueuev1beta2.MultiKueueClusterList
	if err := hub.List(context.Background(), &list); err != nil {
		return nil, fmt.Errorf("list MultiKueueCluster on hub: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, fmt.Errorf("no MultiKueueCluster found on hub; deploy MultiKueue first")
	}

	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		names = append(names, list.Items[i].Name)
	}
	sort.Strings(names)

	out := make([]spokeTarget, 0, len(names))
	for _, name := range names {
		ctxName := "kind-" + name
		c, err := clientForContext(ctxName)
		if err != nil {
			return nil, fmt.Errorf("spoke %s: %w", name, err)
		}
		out = append(out, spokeTarget{name: name, context: ctxName, client: c})
	}
	return out, nil
}

func initClients() error {
	var err error
	hubClient, err = clientForContext(defaultHubContext)
	if err != nil {
		return err
	}

	spokes, err = discoverSpokes(hubClient)
	if err != nil {
		return err
	}
	return nil
}
