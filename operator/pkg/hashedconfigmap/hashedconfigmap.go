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

// Package hashedconfigmap provides utilities for managing ConfigMaps with content-based
// hash suffixes, similar to how kustomize handles ConfigMaps. This approach ensures that
// pods referencing ConfigMaps are automatically restarted when the ConfigMap content changes,
// as the ConfigMap name (and thus the volume reference) changes.
package hashedconfigmap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

// HashSuffixLength is the number of characters to use from the hash for the suffix.
const HashSuffixLength = 10

// HashedConfigMap handles ConfigMaps with content-based hash suffixes.
// It creates new ConfigMaps when content changes (with new hash suffixes) and
// marks old ConfigMaps for deferred cleanup via the tracking client's
// CleanupOrphans mechanism.
type HashedConfigMap struct {
	tc        *tracking.Client
	baseName  string
	namespace string
	dataKey   string
	label     string
}

// New creates a new HashedConfigMap handler.
//
// Parameters:
//   - tc: The tracking client for applying with ownership and deferred cleanup
//   - baseName: The base name for the ConfigMap (hash will be appended as suffix)
//   - namespace: The namespace where ConfigMaps will be created
//   - dataKey: The key to use in the ConfigMap's data field
//   - label: The label key to mark managed ConfigMaps (value will be "true")
func New(tc *tracking.Client, baseName, namespace, dataKey, label string) *HashedConfigMap {
	return &HashedConfigMap{
		tc:        tc,
		baseName:  baseName,
		namespace: namespace,
		dataKey:   dataKey,
		label:     label,
	}
}

// Result contains the result of an Apply operation.
type Result struct {
	// ConfigMapName is the full name of the ConfigMap (base name + hash suffix)
	ConfigMapName string
	// ConfigMap is the applied ConfigMap object
	ConfigMap *corev1.ConfigMap
}

// Apply creates or updates a ConfigMap with a content-based hash suffix using server-side apply.
// The current ConfigMap is applied through the tracking client (ApplyOwned) so that it is
// recorded in the tracked set. Previous ConfigMaps with the same base name and marker label
// are marked for orphan cleanup via MarkForOrphanCleanup — they are not deleted inline.
// CleanupOrphans, called at the end of a successful reconcile, removes them after the
// Deployment has been retargeted to the new hash.
func (h *HashedConfigMap) Apply(ctx context.Context, content string) (*Result, error) {
	log := logf.FromContext(ctx)

	// Generate hash suffix for the ConfigMap name
	hashSuffix := GenerateHashSuffix(content)
	configMapName := fmt.Sprintf("%s-%s", h.baseName, hashSuffix)

	log.Info("Applying hashed ConfigMap", "name", configMapName, "namespace", h.namespace)

	// Create the ConfigMap
	configMap := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "ConfigMap",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      configMapName,
			Namespace: h.namespace,
			Labels: map[string]string{
				h.label: "true",
			},
		},
		Data: map[string]string{
			h.dataKey: content,
		},
	}

	// Apply through the tracking client. ApplyOwned sets ownership labels,
	// controller reference, and records the ConfigMap in the tracked set.
	if err := h.tc.ApplyOwned(ctx, configMap); err != nil {
		return nil, fmt.Errorf("failed to apply ConfigMap %s: %w", configMapName, err)
	}

	// Mark previous hashed ConfigMaps for deferred cleanup.
	if err := h.markPreviousForCleanup(ctx, configMapName); err != nil {
		log.Error(err, "Failed to mark previous ConfigMaps for cleanup")
		// Don't return error - marking failure shouldn't block
	}

	return &Result{
		ConfigMapName: configMapName,
		ConfigMap:     configMap,
	}, nil
}

// markPreviousForCleanup labels previous hashed ConfigMaps with the owner label
// so that CleanupOrphans can find and delete them. They are not added to the
// tracked set, so CleanupOrphans treats them as orphans.
func (h *HashedConfigMap) markPreviousForCleanup(ctx context.Context, currentConfigMapName string) error {
	log := logf.FromContext(ctx)

	// List all ConfigMaps with the managed label
	configMapList := &corev1.ConfigMapList{}
	labelSelector := labels.SelectorFromSet(map[string]string{
		h.label: "true",
	})

	if err := h.tc.List(ctx, configMapList,
		client.InNamespace(h.namespace),
		client.MatchingLabelsSelector{Selector: labelSelector},
	); err != nil {
		return fmt.Errorf("failed to list ConfigMaps: %w", err)
	}

	// Mark previous ConfigMaps (same base name, different hash) for cleanup
	prefix := h.baseName + "-"
	for i := range configMapList.Items {
		cm := &configMapList.Items[i]
		if cm.Name != currentConfigMapName && strings.HasPrefix(cm.Name, prefix) {
			log.Info("Marking previous hashed ConfigMap for cleanup", "name", cm.Name)
			if err := h.tc.MarkForOrphanCleanup(ctx, cm); err != nil {
				log.Error(err, "Failed to mark ConfigMap for cleanup", "name", cm.Name)
			}
		}
	}

	return nil
}

// GenerateHashSuffix generates a short hash suffix from content, similar to kustomize.
// It uses the first HashSuffixLength characters of a SHA256 hash.
func GenerateHashSuffix(content string) string {
	hash := sha256.Sum256([]byte(content))
	return hex.EncodeToString(hash[:])[:HashSuffixLength]
}

// BuildConfigMapName returns the full ConfigMap name for given base name and content.
// This is useful when you need to know the ConfigMap name without applying.
func BuildConfigMapName(baseName, content string) string {
	return fmt.Sprintf("%s-%s", baseName, GenerateHashSuffix(content))
}
