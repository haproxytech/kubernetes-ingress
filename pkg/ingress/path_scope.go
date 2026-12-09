// Copyright 2019 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package ingress

import (
	"strings"

	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
)

// pathScopedSecurityAnnotations lists the annotations whose effect is decided by
// comparing the request path with the path of the annotated route.
//
// Such a rule cannot reliably protect a resource. The same resource has many
// equivalent spellings - repeated slashes, "." and ".." segments, percent-encoded
// characters, "%u" encoding, backslashes, path parameters, encoded NUL - and each
// backend decodes a different subset of them, in a different order. Only the
// component that interprets the request knows which ones apply, so a rule that
// decides on the path is a filter, never an access control. HAProxy documents this
// in "Secure filtering of HTTP requests" (section 7.5 of its configuration manual)
// and reports such rules itself through its "on-unreliable-rules" setting.
//
// Sorted, so that a warning lists the annotations in a stable order, and so that
// the index of a name is its bit in the set below.
var pathScopedSecurityAnnotations = []string{
	"allow-list",
	"auth-secret",
	"auth-type",
	"blacklist",
	"deny-list",
	"whitelist",
}

// Kinds of scope a path-scoped security warning can be about. Part of the key that
// makes a warning emitted once, so an ingress and a ConfigMap sharing a name never
// hide each other.
const (
	pathScopeIngress uint8 = iota
	pathScopeConfigMap
)

// pathScopedSecuritySet is the set of path-scoped security annotations present, one
// bit per name in pathScopedSecurityAnnotations. It is what makes the decision
// unique for a scope: computing it costs a few map lookups and allocates nothing,
// which is what lets the reconciler call this on every pass.
type pathScopedSecuritySet uint8

func pathScopedSecurityOf(annotations map[string]string) pathScopedSecuritySet {
	var set pathScopedSecuritySet
	for i, name := range pathScopedSecurityAnnotations {
		if _, ok := annotations[name]; ok {
			set |= 1 << i
		}
	}
	return set
}

func (s pathScopedSecuritySet) names() []string {
	var found []string
	for i, name := range pathScopedSecurityAnnotations {
		if s&(1<<i) != 0 {
			found = append(found, name)
		}
	}
	return found
}

// PathScopedSecurityAnnotations returns the path-scoped security annotations set
// in annotations, in a stable order. It is empty when the annotations only hold
// settings that do not decide on the request path.
func PathScopedSecurityAnnotations(annotations map[string]string) []string {
	return pathScopedSecurityOf(annotations).names()
}

// pathScopedSecurityWarning keys the once-per-process warning: the scope, plus the
// set of annotations that produced it, so that adding an annotation later warns
// again while a plain reconciliation stays silent.
type pathScopedSecurityWarning struct {
	namespace string
	name      string
	scope     uint8
	set       pathScopedSecuritySet
}

// pathScopedSecurityMessage is the text reported for scope, whose security
// annotations are names. It is kept separate from the emission so that the
// wording can be asserted without touching the logger.
func pathScopedSecurityMessage(scope string, names []string) string {
	return scope + ": annotation(s) " + strings.Join(names, ", ") +
		" decide on the request path, and a path has many equivalent spellings" +
		" (repeated slashes, dots segments, percent-encoded characters, encoded separators," +
		" path parameters, backslashes) that each backend decodes differently." +
		" This therefore filters requests, it does not protect the resource:" +
		" serve the private content from a distinct workload, restrict it with a NetworkPolicy," +
		" or enforce it in the application itself." +
		" See documentation/path-scoped-security.md."
}

// warnPathScopedSecurity reports that the security annotations of the ingress are
// attached to a path. It is called only when a route was created, because an
// ingress without a route exposes nothing.
func (i *Ingress) warnPathScopedSecurity() {
	warnPathScopedSecurity(pathScopeIngress, i.resource.Namespace, i.resource.Name, i.resource.Annotations)
}

// warnConfigMapPathScopedSecurity reports the same limitation for annotations set on
// the main ConfigMap, which apply to every route of every host.
func warnConfigMapPathScopedSecurity(cm *store.ConfigMap) {
	if cm == nil {
		return
	}
	warnPathScopedSecurity(pathScopeConfigMap, cm.Namespace, cm.Name, cm.Annotations)
}

// warnPathScopedSecurity emits the warning once per scope and per set of
// annotations: the reconciler walks the same ingress again on every event, and a
// warning repeated at each pass would only teach operators to ignore it.
//
// Everything but the set computation runs inside the closure, so a pass that has
// nothing new to say only pays a few map lookups and no allocation. The key is
// consumed only when there is something to warn about: an ingress that gains a
// security annotation later must still be reported.
func warnPathScopedSecurity(scope uint8, namespace, name string, annotations map[string]string) {
	set := pathScopedSecurityOf(annotations)
	if set == 0 {
		return
	}
	key := pathScopedSecurityWarning{namespace: namespace, name: name, scope: scope, set: set}
	utils.OnceKey(key, func() {
		var label string
		if scope == pathScopeConfigMap {
			label = "ConfigMap '" + namespace + "/" + name + "'"
		} else {
			label = "Ingress '" + namespace + "/" + name + "'"
		}
		logger.Warning(pathScopedSecurityMessage(label, set.names()))
	})
}
