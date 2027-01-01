/*
Copyright 2025 Konflux CI.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package testutil provides shared test utilities for controller tests.
package testutil

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:staticcheck // dot imports are standard for Ginkgo tests
	. "github.com/onsi/gomega"    //nolint:staticcheck // dot imports are standard for Gomega matchers

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	configv1 "github.com/openshift/api/config/v1"
	consolev1 "github.com/openshift/api/console/v1"
	securityv1 "github.com/openshift/api/security/v1"
)

// TestEnv holds the shared test environment resources.
type TestEnv struct {
	Ctx         context.Context
	Cancel      context.CancelFunc
	TestEnv     *envtest.Environment
	Cfg         *rest.Config
	K8sClient   client.Client
	ObjectStore *manifests.ObjectStore

	// stopManager is set by StartManager and called by TeardownTestEnv to
	// wait for the suite-level manager's goroutines to fully stop.
	stopManager func()

	// crdStagingDir holds temporary CRD directories built by WithoutCRDFiles.
	// TeardownTestEnv removes it.
	crdStagingDir string
}

const (
	// EventuallyTimeout is the default timeout for Eventually blocks in controller tests.
	EventuallyTimeout = 30 * time.Second
	// EventuallyPolling is the default polling interval for Eventually blocks in controller tests.
	EventuallyPolling = time.Second
)

var (
	sharedObjectStore     *manifests.ObjectStore
	sharedObjectStoreOnce sync.Once
	sharedObjectStoreErr  error
)

// TestEnvOption configures the environment built by SetupTestEnv.
type TestEnvOption func(*testEnvOptions)

type testEnvOptions struct {
	excludeCRDFiles sets.Set[string]
}

// WithoutCRDFiles omits CRD manifests from the installed set, named by file base
// name (e.g. "consolelinks.console.openshift.io.yaml"). Use it to model a cluster
// where an optional CRD is absent — for example OpenShift installed without the
// console capability, where console.openshift.io is missing while ClusterVersion
// (and therefore ClusterInfo.IsOpenShift) is still present. The directory holding
// an excluded file is staged into a temporary copy without it, so the other CRDs
// in that directory are still installed.
func WithoutCRDFiles(names ...string) TestEnvOption {
	return func(o *testEnvOptions) {
		if o.excludeCRDFiles == nil {
			o.excludeCRDFiles = sets.New[string]()
		}
		o.excludeCRDFiles.Insert(names...)
	}
}

// SetupTestEnv initializes the test environment for Ginkgo tests.
// Call this in BeforeSuite and store the returned TestEnv.
// The basePath should be the relative path from the test package to the operator root
// (e.g., "..", "..", ".." for internal/controller/buildservice/).
//
// Vendored envtest CRDs:
//   - cert-manager, prometheus: .github/scripts/update-third-party-manifests.sh
//   - enterprise-contract, release: rebuild-upstream-manifests.sh / verify-manifests-in-sync.sh
//   - openshift: .github/scripts/update-openshift-test-crds.sh (pinned github.com/openshift/api)
func SetupTestEnv(basePath string, opts ...TestEnvOption) *TestEnv {
	logf.SetLogger(zap.New(zap.WriteTo(GinkgoWriter), zap.UseDevMode(true)))

	ctx, cancel := context.WithCancel(context.TODO()) //nolint:gosec // cancel is stored in TestEnv and called by the test teardown

	var err error
	err = konfluxv1alpha1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = tenantsync.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = consolev1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = securityv1.Install(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = apiextensionsv1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = certmanagerv1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = configv1.Install(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	objectStore, err := manifests.NewObjectStore(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	options := &testEnvOptions{}
	for _, opt := range opts {
		opt(options)
	}

	By("bootstrapping test environment")
	crdPaths := []string{
		filepath.Join(basePath, "config", "crd", "bases"),
		filepath.Join(basePath, "test", "crds", "cert-manager"),
		filepath.Join(basePath, "test", "crds", "trust-manager"),
		filepath.Join(basePath, "test", "crds", "prometheus"),
		filepath.Join(basePath, "test", "crds", "enterprise-contract"),
		filepath.Join(basePath, "test", "crds", "release"),
		filepath.Join(basePath, "test", "crds", "openshift"),
		filepath.Join(basePath, "test", "crds", "kueue"),
	}
	crdStagingDir := ""
	if options.excludeCRDFiles.Len() > 0 {
		crdStagingDir, crdPaths = stageCRDPathsWithout(crdPaths, options.excludeCRDFiles)
	}
	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     crdPaths,
		ErrorIfCRDPathMissing: true,
	}

	if binDir := GetFirstFoundEnvTestBinaryDir(basePath); binDir != "" {
		testEnv.BinaryAssetsDirectory = binDir
	}

	cfg, err := testEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	Expect(cfg).NotTo(BeNil())

	k8sClient, err := client.New(cfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient).NotTo(BeNil())

	return &TestEnv{
		Ctx:         ctx,
		Cancel:      cancel,
		TestEnv:     testEnv,
		Cfg:         cfg,
		K8sClient:   k8sClient,
		ObjectStore: objectStore,

		crdStagingDir: crdStagingDir,
	}
}

// TeardownTestEnv tears down the test environment.
// Call this in AfterSuite.
func TeardownTestEnv(env *TestEnv) {
	By("tearing down the test environment")
	env.Cancel()
	if env.stopManager != nil {
		env.stopManager()
	}
	err := env.TestEnv.Stop()
	Expect(err).NotTo(HaveOccurred())
	if env.crdStagingDir != "" {
		Expect(os.RemoveAll(env.crdStagingDir)).To(Succeed())
	}
}

// GetFirstFoundEnvTestBinaryDir locates the first binary in the specified path.
func GetFirstFoundEnvTestBinaryDir(basePath string) string {
	binPath := filepath.Join(basePath, "bin", "k8s")
	entries, err := os.ReadDir(binPath)
	if err != nil {
		logf.Log.Error(err, "Failed to read directory", "path", binPath)
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return filepath.Join(binPath, entry.Name())
		}
	}
	return ""
}

// stageCRDPathsWithout returns a temporary root and a rewritten CRD path list in
// which every directory containing an excluded file is replaced by a copy of that
// directory without the excluded files. Directories with nothing to exclude are
// passed through unchanged. The caller owns the returned root and must remove it.
func stageCRDPathsWithout(paths []string, exclude sets.Set[string]) (string, []string) {
	root, err := os.MkdirTemp("", "konflux-envtest-crds-")
	Expect(err).NotTo(HaveOccurred())

	matched := sets.New[string]()
	staged := make([]string, 0, len(paths))
	for i, dir := range paths {
		entries, err := os.ReadDir(dir)
		Expect(err).NotTo(HaveOccurred())

		if !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return exclude.Has(e.Name()) }) {
			staged = append(staged, dir)
			continue
		}

		target := filepath.Join(root, fmt.Sprintf("%d-%s", i, filepath.Base(dir)))
		Expect(os.MkdirAll(target, 0o750)).To(Succeed())
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if exclude.Has(e.Name()) {
				matched.Insert(e.Name())
				continue
			}
			//nolint:gosec // G304 - dir is one of the fixed CRD paths above and
			// the name comes from reading that directory, not from test input.
			content, err := os.ReadFile(filepath.Join(dir, e.Name()))
			Expect(err).NotTo(HaveOccurred())
			//nolint:gosec // G703 - target is under the temp root created above
			// and the name is a base name from os.ReadDir, so it cannot escape.
			Expect(os.WriteFile(filepath.Join(target, e.Name()), content, 0o600)).To(Succeed())
		}
		staged = append(staged, target)
	}

	// Fail loudly rather than silently installing a CRD the caller asked to omit:
	// a renamed manifest would otherwise turn the caller's test into a no-op.
	Expect(exclude.Difference(matched).UnsortedList()).To(BeEmpty(),
		"WithoutCRDFiles named files that do not exist in any CRD directory")

	return root, staged
}

// GetTestObjectStore returns a shared ObjectStore for non-Ginkgo tests.
// It is initialized once and reused across all tests.
func GetTestObjectStore(t *testing.T) *manifests.ObjectStore {
	t.Helper()
	sharedObjectStoreOnce.Do(func() {
		err := konfluxv1alpha1.AddToScheme(scheme.Scheme)
		if err != nil {
			sharedObjectStoreErr = err
			return
		}
		sharedObjectStore, sharedObjectStoreErr = manifests.NewObjectStore(scheme.Scheme)
	})
	if sharedObjectStoreErr != nil {
		t.Fatalf("failed to create ObjectStore: %v", sharedObjectStoreErr)
	}
	return sharedObjectStore
}

// NewTestManager creates a controller-runtime manager suitable for use in envtest suites.
// Metrics server, health probes, and leader election are disabled so the manager
// can be started without claiming ports or acquiring locks.
// SkipNameValidation is set to true to prevent "controller already registered" panics
// that can occur when the same controller name is registered across test runs in the
// same process (consistent with the pattern used in notification-service).
func NewTestManager(env *TestEnv) ctrl.Manager {
	skipNameValidation := true
	mgr, err := ctrl.NewManager(env.Cfg, ctrl.Options{
		Scheme:                 scheme.Scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		LeaderElection:         false,
		Controller: config.Controller{
			SkipNameValidation: &skipNameValidation,
		},
	})
	Expect(err).NotTo(HaveOccurred())
	return mgr
}

// StartManager starts mgr in a goroutine tied to env.Ctx and blocks until the
// informer cache has synced. Must be called after all SetupWithManager calls.
// The returned stop function is stored on env and called automatically by
// TeardownTestEnv to wait for the manager's goroutines to fully stop.
//
// Note: use the suite-level k8sClient (direct API server client) for test assertions,
// not mgr.GetClient() (cache-backed). Asserting against the live API server state
// avoids cache staleness and keeps test setup and assertions on the same client.
// See: https://github.com/konflux-ci/notification-service/tree/main/internal/controller
func StartManager(env *TestEnv, mgr ctrl.Manager) {
	env.stopManager = StartManagerWithContext(env.Ctx, mgr)
}

// DeleteAndWait deletes obj from the cluster if it exists and blocks until it is fully gone.
// It is a no-op when the object is already absent. Any unexpected error fails the test immediately.
func DeleteAndWait(ctx context.Context, c client.Client, obj client.Object) {
	key := client.ObjectKeyFromObject(obj)
	err := c.Get(ctx, key, obj)
	if errors.IsNotFound(err) {
		return
	}
	Expect(err).NotTo(HaveOccurred())
	// NotFound is success: a concurrent reconciler may delete the object between Get and
	// Delete (common in DeferCleanup while the manager is still running).
	Expect(client.IgnoreNotFound(c.Delete(ctx, obj))).To(Succeed())
	Eventually(func(g Gomega) {
		err := c.Get(ctx, key, obj)
		if errors.IsNotFound(err) {
			return // object is gone: success
		}
		// Propagate unexpected errors (e.g. network failure, unauthorized) immediately
		// rather than masking them as a generic timeout.
		g.Expect(err).NotTo(HaveOccurred(), "unexpected error while waiting for deletion of %s", key)
		// Re-issue delete in case an in-flight reconcile recreated the object.
		// After the parent CR is gone no new reconciles trigger, so this converges.
		_ = c.Delete(ctx, obj) //nolint:errcheck
		g.Expect(false).To(BeTrue(), "object %s still exists, waiting for deletion", key)
	}).WithTimeout(20 * time.Second).WithPolling(250 * time.Millisecond).Should(Succeed())
}

// DeferCleanupParentAndChildren registers a single DeferCleanup that deletes the parent
// CR first (stopping the reconciler), then deletes orphaned cluster-scoped children
// that envtest's missing GC won't cascade-delete. This avoids the Ginkgo DeferCleanup
// LIFO ordering issue where separate DeferCleanup calls would delete children first
// while the reconciler is still active and recreating them.
func DeferCleanupParentAndChildren(c client.Client, parent client.Object, children ...client.Object) {
	DeferCleanup(func(ctx context.Context) {
		DeleteAndWait(ctx, c, parent)
		for _, child := range children {
			DeleteAndWait(ctx, c, child)
		}
	})
}

// StartManagerWithContext starts mgr in a goroutine tied to the provided context and
// blocks until the informer cache has synced. It returns a stop function that waits
// (with a bounded timeout of EventuallyTimeout) for mgr.Start() to fully return
// (i.e. all informer goroutines have drained). If the manager does not stop within
// the timeout, the stop function fails the test with a diagnostic message.
// Callers must cancel ctx and then call the returned stop function to ensure clean
// shutdown — typically via DeferCleanup. Use this for per-test managers whose
// lifecycle should be shorter than the suite (e.g. stop them via DeferCleanup when
// different tests need different reconciler configurations).
func StartManagerWithContext(ctx context.Context, mgr ctrl.Manager) func() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer GinkgoRecover()
		Expect(mgr.Start(ctx)).To(Succeed())
	}()
	// Use a dedicated timeout context for cache sync so that WaitForCacheSync —
	// a blocking call — has a hard upper bound. The outer ctx has no deadline
	// (it is a WithCancel of context.TODO()), so without this the call could
	// block indefinitely and Eventually's timeout would never fire.
	syncCtx, syncCancel := context.WithTimeout(ctx, EventuallyTimeout)
	defer syncCancel()
	Expect(mgr.GetCache().WaitForCacheSync(syncCtx)).To(BeTrue())

	return func() {
		select {
		case <-done:
		case <-time.After(EventuallyTimeout):
			Fail("manager did not stop within " + EventuallyTimeout.String() + " after context cancellation")
		}
	}
}

// UpdateWithRetry re-fetches obj in place, applies mutate, and retries on
// HTTP 409 conflicts caused by concurrent controller reconciles. obj must
// already exist and have a valid Namespace/Name; mutate must be idempotent
// across retries and target the same object instance passed in. Non-conflict
// errors (such as NotFound or webhook rejections) are not retried, and any
// error fails the current Ginkgo spec via Expect.
func UpdateWithRetry(ctx context.Context, c client.Client, obj client.Object, mutate func()) {
	GinkgoHelper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			return err
		}
		mutate()
		return c.Update(ctx, obj)
	})
	Expect(err).NotTo(HaveOccurred())
}
