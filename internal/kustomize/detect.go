// Package kustomize detects kustomization files and parses the path
// references they contain, keeping exact source ranges.
//
// It deliberately does not render anything: rendering is delegated to the
// official Kustomize API (sigs.k8s.io/kustomize/api) in a later milestone.
package kustomize

import (
	"path/filepath"
	"slices"

	"sigs.k8s.io/kustomize/api/konfig"
)

// FileNames returns the kustomization file names Kustomize recognizes, in
// Kustomize's own precedence order.
func FileNames() []string {
	return konfig.RecognizedKustomizationFileNames()
}

// IsKustomizationFile reports whether path's base name is a recognized
// kustomization file name.
func IsKustomizationFile(path string) bool {
	return slices.Contains(FileNames(), filepath.Base(path))
}
