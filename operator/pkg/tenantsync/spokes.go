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

package tenantsync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// DefaultSpokeKubeconfigDir is the CronJob mount root for spoke kubeconfigs.
// Expected layout (one directory per spoke, Secret key projected as kubeconfig):
//
//	/var/run/spoke-kubeconfigs/<spoke-name>/kubeconfig
const DefaultSpokeKubeconfigDir = "/var/run/spoke-kubeconfigs"

// SpokeKubeconfigFileName is the file name projected from each Secret key.
const SpokeKubeconfigFileName = "kubeconfig"

// SpokeLabel is the label used to discover spoke kubeconfig Secrets and to
// extract the spoke name. The Kind wiring labels spoke Secrets with
// multikueue.konflux-ci.dev/spoke=<spoke-name>.
const SpokeLabel = "multikueue.konflux-ci.dev/spoke"

// DefaultSpokeKubeconfigSelector selects all Secrets with the SpokeLabel.
const DefaultSpokeKubeconfigSelector = SpokeLabel

// DefaultSpokeSecretNamespace is the namespace where the CronJob discovers
// spoke kubeconfig Secrets when using label selector discovery.
const DefaultSpokeSecretNamespace = "tenant-sync"

const (
	// maxSpokeSecrets caps Secrets matched by the selector before usability
	// filtering (not a cap on usable spokes alone).
	maxSpokeSecrets = 64
	// maxSpokeNameLen keeps spoke names as short DNS labels. Originally
	// constrained by the "spoke-" volume name prefix (63 − 6 = 57); kept at
	// 57 for backward compatibility with the dir-based layout.
	maxSpokeNameLen = 57
)

// spokeNamePattern is a DNS label (no dots/slashes); empty is rejected by validateSpokeName.
var spokeNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ClientFromREST builds a controller-runtime client from a REST config.
func ClientFromREST(scheme *runtime.Scheme, cfg *rest.Config) (client.Client, error) {
	return client.New(cfg, client.Options{Scheme: scheme})
}

// ClientFromKubeconfigFile builds a client from a kubeconfig file path.
func ClientFromKubeconfigFile(scheme *runtime.Scheme, path string) (client.Client, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig %s: %w", path, err)
	}
	return ClientFromREST(scheme, cfg)
}

// ClientFromKubeconfigBytes builds a client from raw kubeconfig bytes (Secret data).
func ClientFromKubeconfigBytes(scheme *runtime.Scheme, data []byte) (client.Client, error) {
	cfg, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		return nil, fmt.Errorf("parse kubeconfig bytes: %w", err)
	}
	return ClientFromREST(scheme, cfg)
}

// InClusterClient builds a client using the pod's ServiceAccount.
func InClusterClient(scheme *runtime.Scheme) (client.Client, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster config: %w", err)
	}
	return ClientFromREST(scheme, cfg)
}

// ListSpokeKubeconfigPaths returns <dir>/<spoke>/kubeconfig paths that exist.
// Spoke name is the subdirectory name (stable for logs / CR refs).
// Non-directory entries under dir are ignored. Each spoke subdirectory must
// contain a readable kubeconfig file — missing or unreadable mounts fail the
// listing so a partial mount cannot yield a silent subset sync.
func ListSpokeKubeconfigPaths(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read spoke kubeconfig dir %s: %w", dir, err)
	}
	var paths []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		spoke := e.Name()
		p := filepath.Join(dir, spoke, SpokeKubeconfigFileName)
		fi, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf(
					"spoke directory %q exists but %s is missing (incomplete mount?)",
					spoke, SpokeKubeconfigFileName)
			}
			return nil, fmt.Errorf("stat spoke kubeconfig %s: %w", p, err)
		}
		if fi.IsDir() {
			return nil, fmt.Errorf("spoke kubeconfig path %s is a directory, want a file", p)
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths, nil
}

// SpokesFromKubeconfigDir builds Spoke clients from DefaultSpokeKubeconfigDir layout.
func SpokesFromKubeconfigDir(scheme *runtime.Scheme, dir string) ([]Spoke, error) {
	paths, err := ListSpokeKubeconfigPaths(dir)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no spoke kubeconfigs found under %s (want <spoke>/%s)", dir, SpokeKubeconfigFileName)
	}
	spokes := make([]Spoke, 0, len(paths))
	for _, path := range paths {
		c, err := ClientFromKubeconfigFile(scheme, path)
		if err != nil {
			return nil, fmt.Errorf("spoke %s: %w", path, err)
		}
		name := filepath.Base(filepath.Dir(path))
		spokes = append(spokes, Spoke{Name: name, Client: c})
	}
	return spokes, nil
}

// SpokesFromSecretSelector lists Secrets in namespace matching selectorStr,
// reads the spoke name from the SpokeLabel, reads the kubeconfig from the
// SpokeKubeconfigFileName data key, and builds spoke clients. Secrets missing
// the spoke label value or kubeconfig key are skipped and logged. Returns
// error on zero usable Secrets, invalid selector, duplicate spoke names,
// cap overflow, or bad kubeconfig data.
func SpokesFromSecretSelector(
	ctx context.Context,
	cl client.Client,
	scheme *runtime.Scheme,
	namespace, selectorStr string,
) ([]Spoke, error) {
	log := logr.FromContextOrDiscard(ctx)

	selector, err := labels.Parse(selectorStr)
	if err != nil {
		return nil, fmt.Errorf("invalid spoke kubeconfig selector %q: %w", selectorStr, err)
	}

	var secrets corev1.SecretList
	if err := cl.List(ctx, &secrets,
		client.InNamespace(namespace),
		client.MatchingLabelsSelector{Selector: selector}); err != nil {
		return nil, fmt.Errorf("list spoke kubeconfig secrets in %s: %w", namespace, err)
	}

	if len(secrets.Items) > maxSpokeSecrets {
		return nil, fmt.Errorf("selector %q matched %d secrets in %s, exceeds cap %d",
			selectorStr, len(secrets.Items), namespace, maxSpokeSecrets)
	}

	var spokes []Spoke
	seenSpoke := make(map[string]string, len(secrets.Items))

	for i := range secrets.Items {
		s := &secrets.Items[i]
		spokeName := s.Labels[SpokeLabel]
		if spokeName == "" {
			log.Info("skipping spoke secret: missing spoke label value",
				"secret", s.Name, "label", SpokeLabel)
			continue
		}
		if err := validateSpokeName(spokeName); err != nil {
			log.Info("skipping spoke secret: invalid spoke name",
				"secret", s.Name, "spokeName", spokeName, "error", err.Error())
			continue
		}
		kubeconfigData, ok := s.Data[SpokeKubeconfigFileName]
		if !ok {
			log.Info("skipping spoke secret: missing kubeconfig key",
				"secret", s.Name, "key", SpokeKubeconfigFileName)
			continue
		}
		if prev, dup := seenSpoke[spokeName]; dup {
			return nil, fmt.Errorf("duplicate spoke name %q in secrets %s and %s",
				spokeName, prev, s.Name)
		}
		seenSpoke[spokeName] = s.Name

		c, err := ClientFromKubeconfigBytes(scheme, kubeconfigData)
		if err != nil {
			return nil, fmt.Errorf("spoke secret %s/%s: %w", namespace, s.Name, err)
		}
		spokes = append(spokes, Spoke{Name: spokeName, Client: c})
	}

	if len(spokes) == 0 {
		return nil, fmt.Errorf("no usable spoke kubeconfig secrets found in %s matching selector %q "+
			"(need label %s=<name> and data key %q)",
			namespace, selectorStr, SpokeLabel, SpokeKubeconfigFileName)
	}

	sort.Slice(spokes, func(i, j int) bool { return spokes[i].Name < spokes[j].Name })
	return spokes, nil
}

func validateSpokeName(name string) error {
	if name == "" {
		return fmt.Errorf("spokeName must not be empty")
	}
	if len(name) > maxSpokeNameLen {
		return fmt.Errorf("spokeName %q exceeds max length %d",
			name, maxSpokeNameLen)
	}
	if !spokeNamePattern.MatchString(name) {
		return fmt.Errorf("spokeName %q must be a DNS label (lowercase alphanumeric and '-', no '/', '.', or '..')", name)
	}
	return nil
}
