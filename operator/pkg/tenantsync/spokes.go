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
	"fmt"
	"os"
	"path/filepath"
	"sort"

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
