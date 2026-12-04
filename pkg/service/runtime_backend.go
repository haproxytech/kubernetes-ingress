package service

import (
	"fmt"

	"github.com/haproxytech/kubernetes-ingress/pkg/store"
)

func (s *Service) hasStandaloneBackend() bool {
	return s.standalone && s.ingress != nil && s.ingress.Name != ""
}

// runtimeBackendOwner selects by the actual HAProxy backend identity. A default
// backend follows this same path; it need not have passed through ingress.handlePath.
func (s *Service) runtimeBackendOwner(k8s store.K8s, create bool) (*store.RuntimeBackend, error) {
	port := s.path.SvcPortResolved
	if port == nil {
		return nil, fmt.Errorf("service %s/%s: runtime backend requires a resolved port", s.resource.Namespace, s.resource.Name)
	}
	name := ""
	if s.backend != nil {
		name = s.backend.Name
	}
	if s.hasStandaloneBackend() && name == "" {
		var err error
		name, err = s.GetBackendName()
		if err != nil {
			return nil, err
		}
	}
	ns := k8s.Namespaces[s.resource.Namespace]
	if ns == nil {
		if !create {
			return nil, nil
		}
		ns = k8s.GetNamespace(s.resource.Namespace)
	}
	var owners map[string]*store.RuntimeBackend
	key := port.Name
	if s.hasStandaloneBackend() {
		key = name
		if ns.HAProxyRuntimeStandalone == nil {
			if !create {
				return nil, nil
			}
			ns.HAProxyRuntimeStandalone = map[string]map[string]map[string]*store.RuntimeBackend{}
		}
		ports := ns.HAProxyRuntimeStandalone[s.resource.Name]
		if ports == nil {
			if !create {
				return nil, nil
			}
			ports = map[string]map[string]*store.RuntimeBackend{}
			ns.HAProxyRuntimeStandalone[s.resource.Name] = ports
		}
		owners = ports[port.Name]
		if owners == nil && create {
			owners = map[string]*store.RuntimeBackend{}
			ports[port.Name] = owners
		}
	} else {
		if ns.HAProxyRuntime == nil {
			if !create {
				return nil, nil
			}
			ns.HAProxyRuntime = map[string]map[string]*store.RuntimeBackend{}
		}
		owners = ns.HAProxyRuntime[s.resource.Name]
		if owners == nil && create {
			owners = map[string]*store.RuntimeBackend{}
			ns.HAProxyRuntime[s.resource.Name] = owners
		}
	}
	owner := owners[key]
	if owner == nil && create {
		owner = &store.RuntimeBackend{Name: name, HAProxySrvs: map[string]*store.HAProxySrv{}}
		if s.resource.DNS == "" {
			owner.SetEndpoints(k8s.ServiceEndpoints(s.resource.Namespace, s.resource.Name)[port.Name])
		}
		owners[key] = owner
	}
	if owner != nil {
		owner.Referenced = true
		if name != "" {
			owner.Name = name
		}
	}
	return owner, nil
}
