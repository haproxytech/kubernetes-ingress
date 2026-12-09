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
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/haproxytech/kubernetes-ingress/pkg/store"
)

func TestPathScopedSecurityAnnotations(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		want        []string
	}{
		{
			name:        "no annotation",
			annotations: nil,
			want:        nil,
		},
		{
			name:        "authentication",
			annotations: map[string]string{"auth-type": "basic-auth"},
			want:        []string{"auth-type"},
		},
		{
			name: "authentication and access control, stable order",
			annotations: map[string]string{
				"auth-type":   "basic-auth",
				"auth-secret": "default/credentials",
				"allow-list":  "10.0.0.0/8",
			},
			want: []string{"allow-list", "auth-secret", "auth-type"},
		},
		{
			name:        "deprecated access control names",
			annotations: map[string]string{"whitelist": "10.0.0.0/8", "blacklist": "192.0.2.1"},
			want:        []string{"blacklist", "whitelist"},
		},
		{
			name: "settings that do not decide on the path are ignored",
			annotations: map[string]string{
				"ssl-redirect": "true",
				"path-rewrite": "/",
				"set-host":     "example.com",
			},
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, PathScopedSecurityAnnotations(tt.annotations))
		})
	}
}

func TestPathScopedSecurityMessage(t *testing.T) {
	msg := pathScopedSecurityMessage("Ingress 'demo/admin'", []string{"auth-type", "allow-list"})

	assert.Contains(t, msg, "Ingress 'demo/admin'")
	assert.Contains(t, msg, "auth-type, allow-list")
	// The two claims an operator must read: this is a filter, and where to look.
	assert.Contains(t, msg, "does not protect the resource")
	assert.Contains(t, msg, "documentation/path-scoped-security.md")
	assert.False(t, strings.Contains(msg, "%!"))
}

// captureLog redirects the standard logger, which the controller logger writes
// through, and returns the buffer collecting the messages.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	previous := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	return buf
}

func TestIngressWarnsOnceAboutPathScopedSecurity(t *testing.T) {
	buf := captureLog(t)
	ing := Ingress{resource: &store.Ingress{IngressCore: store.IngressCore{
		Namespace:   "demo",
		Name:        "admin",
		Annotations: map[string]string{"auth-type": "basic-auth", "auth-secret": "demo/credentials"},
	}}}

	// The reconciler walks the same ingress on every event: one warning only.
	ing.warnPathScopedSecurity()
	ing.warnPathScopedSecurity()

	out := buf.String()
	assert.Equal(t, 1, strings.Count(out, "path-scoped-security.md"))
	assert.Contains(t, out, "Ingress 'demo/admin'")
	assert.Contains(t, out, "auth-secret, auth-type")
}

func TestIngressWarnsWhenTheAnnotationIsAddedLater(t *testing.T) {
	buf := captureLog(t)
	ing := Ingress{resource: &store.Ingress{IngressCore: store.IngressCore{
		Namespace:   "demo",
		Name:        "late",
		Annotations: map[string]string{"ssl-redirect": "true"},
	}}}

	// Nothing to report: the once key must not be consumed here, or the warning
	// would never appear once the security annotation is added.
	ing.warnPathScopedSecurity()
	assert.Empty(t, buf.String())

	ing.resource.Annotations["auth-type"] = "basic-auth"
	ing.warnPathScopedSecurity()

	assert.Contains(t, buf.String(), "Ingress 'demo/late'")
	assert.Contains(t, buf.String(), "auth-type")
}

func TestConfigMapWarnsOncePerAnnotationSet(t *testing.T) {
	buf := captureLog(t)
	cm := &store.ConfigMap{
		Namespace:   "haproxy-controller",
		Name:        "haproxy-ingress",
		Annotations: map[string]string{"allow-list": "10.0.0.0/8"},
	}

	warnConfigMapPathScopedSecurity(cm)
	warnConfigMapPathScopedSecurity(cm)
	assert.Equal(t, 1, strings.Count(buf.String(), "ConfigMap 'haproxy-controller/haproxy-ingress'"))

	// An ingress and a ConfigMap sharing a name must not hide each other.
	ing := Ingress{resource: &store.Ingress{IngressCore: store.IngressCore{
		Namespace:   "haproxy-controller",
		Name:        "haproxy-ingress",
		Annotations: map[string]string{"allow-list": "10.0.0.0/8"},
	}}}
	ing.warnPathScopedSecurity()
	assert.Contains(t, buf.String(), "Ingress 'haproxy-controller/haproxy-ingress'")
}

func TestIngressDoesNotWarnWithoutPathScopedAnnotations(t *testing.T) {
	buf := captureLog(t)
	ing := Ingress{resource: &store.Ingress{IngressCore: store.IngressCore{
		Namespace:   "demo",
		Name:        "public",
		Annotations: map[string]string{"ssl-redirect": "true"},
	}}}

	ing.warnPathScopedSecurity()

	assert.Empty(t, buf.String())
}
