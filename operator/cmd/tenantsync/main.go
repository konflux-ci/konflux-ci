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

// Command tenantsync runs one MultiKueue hub→spoke tenant Namespace/LocalQueue sync.
//
// Library: github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync (issue #10709).
//
// Kind (host, admin spoke kubeconfigs):
//
//	go run ./cmd/tenantsync \
//	  --hub-context kind-konflux-hub \
//	  --spoke-kubeconfig /tmp/.../konflux-spoke-1.kubeconfig \
//	  --spoke-kubeconfig /tmp/.../konflux-spoke-2.kubeconfig
//
// In-cluster CronJob/Job (hub SA + spoke Secrets discovered by label):
//
//	tenantsync --in-cluster --spoke-kubeconfig-selector multikueue.konflux-ci.dev/spoke
//
// Mount layout: /var/run/spoke-kubeconfigs/<spoke-name>/kubeconfig
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/go-logr/logr"
	"github.com/go-logr/zapr"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("value must not be empty")
	}
	*s = append(*s, v)
	return nil
}

func main() {
	var (
		hubContext              string
		hubKubeconfig           string
		inCluster               bool
		spokeKubeconfigs        stringList
		spokeNames              stringList
		spokeKubeconfigDir      string
		spokeKubeconfigSelector string
		hubID                   string
		tenantSelector          string
		spokeClusterQueue       string
	)

	flag.StringVar(&hubContext, "hub-context", "kind-konflux-hub", "kubectl context for the hub (when not --in-cluster)")
	flag.StringVar(&hubKubeconfig, "hub-kubeconfig", "", "optional explicit hub kubeconfig path")
	flag.BoolVar(&inCluster, "in-cluster", false, "use in-cluster config for the hub (CronJob/Job)")
	flag.Var(&spokeKubeconfigs, "spoke-kubeconfig", "spoke kubeconfig path (repeatable)")
	flag.Var(&spokeNames, "spoke-name", "optional spoke name for logs (parallel to --spoke-kubeconfig)")
	flag.StringVar(&spokeKubeconfigDir, "spoke-kubeconfig-dir", "",
		fmt.Sprintf("directory of mounted spoke kubeconfigs (layout <spoke>/%s); default empty",
			tenantsync.SpokeKubeconfigFileName))
	flag.StringVar(&spokeKubeconfigSelector, "spoke-kubeconfig-selector", "",
		fmt.Sprintf("label selector for spoke kubeconfig Secrets in %s namespace (--in-cluster mode)",
			tenantsync.DefaultSpokeSecretNamespace))
	flag.StringVar(&hubID, "hub-id", "", "hub identity annotation value (default: hub kube-system UID)")
	flag.StringVar(&tenantSelector, "tenant-selector", tenantsync.DefaultTenantSelector,
		"hub namespace label selector")
	flag.StringVar(&spokeClusterQueue, "spoke-cluster-queue", tenantsync.DefaultSpokeClusterQueue,
		"ClusterQueue name forced on spoke LocalQueues")
	flag.Parse()

	// Cancel on SIGTERM/SIGINT so Job activeDeadlineSeconds / pod kill stops Sync.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, runOptions{
		hubContext:              hubContext,
		hubKubeconfig:           hubKubeconfig,
		inCluster:               inCluster,
		spokeKubeconfigs:        spokeKubeconfigs,
		spokeNames:              spokeNames,
		spokeKubeconfigDir:      spokeKubeconfigDir,
		spokeKubeconfigSelector: spokeKubeconfigSelector,
		hubID:                   hubID,
		tenantSelector:          tenantSelector,
		spokeClusterQueue:       spokeClusterQueue,
	}); err != nil {
		fatal(err)
	}
}

type runOptions struct {
	hubContext              string
	hubKubeconfig           string
	inCluster               bool
	spokeKubeconfigs        stringList
	spokeNames              stringList
	spokeKubeconfigDir      string
	spokeKubeconfigSelector string
	hubID                   string
	tenantSelector          string
	spokeClusterQueue       string
}

func run(ctx context.Context, opts runOptions) error {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return err
	}
	if err := rbacv1.AddToScheme(scheme); err != nil {
		return err
	}
	if err := tenantsync.AddToScheme(scheme); err != nil {
		return err
	}

	hub, err := buildHubClient(scheme, opts.inCluster, opts.hubKubeconfig, opts.hubContext)
	if err != nil {
		return fmt.Errorf("hub client: %w", err)
	}

	var spokes []tenantsync.Spoke
	if opts.spokeKubeconfigSelector != "" {
		if opts.spokeKubeconfigDir != "" || len(opts.spokeKubeconfigs) > 0 {
			return fmt.Errorf("use --spoke-kubeconfig-selector alone, not with --spoke-kubeconfig-dir or --spoke-kubeconfig")
		}
		spokes, err = tenantsync.SpokesFromSecretSelector(ctx, hub, scheme,
			tenantsync.DefaultSpokeSecretNamespace, opts.spokeKubeconfigSelector)
	} else {
		spokes, err = buildSpokes(scheme, opts.spokeKubeconfigDir, opts.spokeKubeconfigs, opts.spokeNames)
	}
	if err != nil {
		return err
	}

	syncer := &tenantsync.Syncer{
		Hub:    hub,
		Spokes: spokes,
		Config: tenantsync.Config{
			HubID:             opts.hubID,
			TenantSelector:    opts.tenantSelector,
			SpokeClusterQueue: opts.spokeClusterQueue,
			Logger:            mustLogger(),
		},
	}
	return syncer.Sync(ctx)
}

func buildHubClient(scheme *runtime.Scheme, inCluster bool, kubeconfigPath, contextName string) (client.Client, error) {
	if inCluster {
		return tenantsync.InClusterClient(scheme)
	}
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfigPath != "" {
		loadingRules.ExplicitPath = kubeconfigPath
	}
	overrides := &clientcmd.ConfigOverrides{}
	if contextName != "" {
		overrides.CurrentContext = contextName
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
	if err != nil {
		return nil, err
	}
	return tenantsync.ClientFromREST(scheme, cfg)
}

func buildSpokes(scheme *runtime.Scheme, dir string, files, names stringList) ([]tenantsync.Spoke, error) {
	if dir != "" {
		if len(files) > 0 {
			return nil, fmt.Errorf("use either --spoke-kubeconfig-dir or --spoke-kubeconfig, not both")
		}
		return tenantsync.SpokesFromKubeconfigDir(scheme, dir)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("at least one --spoke-kubeconfig or --spoke-kubeconfig-dir is required")
	}
	spokes := make([]tenantsync.Spoke, 0, len(files))
	for i, path := range files {
		if strings.TrimSpace(path) == "" {
			return nil, fmt.Errorf("--spoke-kubeconfig path must not be empty")
		}
		c, err := tenantsync.ClientFromKubeconfigFile(scheme, path)
		if err != nil {
			return nil, fmt.Errorf("spoke client %s: %w", path, err)
		}
		name := path
		if i < len(names) && names[i] != "" {
			name = names[i]
		}
		spokes = append(spokes, tenantsync.Spoke{Name: name, Client: c})
	}
	return spokes, nil
}

func mustLogger() logr.Logger {
	z, err := zap.NewProduction()
	if err != nil {
		z = zap.NewNop()
	}
	return zapr.NewLogger(z)
}

// fatalExit is swapped in tests to avoid terminating the process.
var fatalExit = os.Exit

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	fatalExit(1)
}
