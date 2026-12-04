package store

import "github.com/haproxytech/kubernetes-ingress/pkg/utils"

// SetEndpoints installs a fresh complete desired set, never a consumed worklist.
// Missing endpoints become pending removals before any runtime callback runs.
func (backend *RuntimeBackend) SetEndpoints(desired RuntimeEndpoints) {
	backend.Endpoints = utils.CopyMap(desired)
	for _, server := range backend.HAProxySrvs {
		if _, wanted := desired[RuntimeEndpoint{Address: server.Address, Port: server.Port}]; !wanted {
			server.Address, server.Port, server.Modified = "", 1, true
		}
	}
}

// Missing ports receive an empty desired set too. Each actual backend keeps its
// own slots and failure state; callback consumption cannot affect another owner.
func reconcileRuntimeEndpoints(backend *RuntimeBackend, desired RuntimeEndpoints, sync func(*RuntimeBackend) error) {
	backend.SetEndpoints(desired)
	if sync != nil && backend.Name != "" {
		if err := sync(backend); err != nil {
			backend.DynUpdateFailed = true
			logger.Warning(err)
		}
	}
}

// ServiceEndpoints returns a fresh aggregation of live EndpointSlices. Runtime
// endpoint maps are consumed worklists and cannot seed a different backend.
func (k K8s) ServiceEndpoints(namespace, service string) map[string]RuntimeEndpoints {
	if ns := k.Namespaces[namespace]; ns != nil {
		return getEndpoints(ns.Endpoints[service])
	}
	return map[string]RuntimeEndpoints{}
}

// ForEachRuntimeBackend visits actual HAProxy owners, not unnamed endpoint
// placeholders. Ordinary and standalone backends share the same lifecycle rules.
func (k K8s) ForEachRuntimeBackend(visit func(*RuntimeBackend)) {
	for _, ns := range k.Namespaces {
		for _, ports := range ns.HAProxyRuntime {
			for _, backend := range ports {
				if backend != nil && backend.Name != "" {
					visit(backend)
				}
			}
		}
		for _, ports := range ns.HAProxyRuntimeStandalone {
			for _, names := range ports {
				for _, backend := range names {
					if backend != nil && backend.Name != "" {
						visit(backend)
					}
				}
			}
		}
	}
}

// HasPendingServerWork includes confirmed runtime deletions whose final file
// cleanup has not committed yet. Quiet COMMANDs must retry failed commits too.
func (k K8s) HasPendingServerWork() bool {
	pending := false
	k.ForEachRuntimeBackend(func(backend *RuntimeBackend) {
		if backend.DynUpdateFailed {
			pending = true
		}
		for _, server := range backend.HAProxySrvs {
			if server.Address == "" {
				pending = true
			}
		}
	})
	return pending
}

func cleanRuntimeBackend(backend *RuntimeBackend) bool {
	referenced := backend.Referenced
	backend.Referenced, backend.DynUpdateFailed = false, false
	for name, server := range backend.HAProxySrvs {
		if server.Deleted {
			delete(backend.HAProxySrvs, name)
		} else {
			server.Modified = false
		}
	}
	return !referenced && len(backend.HAProxySrvs) == 0 && len(backend.Endpoints) == 0
}

func cleanRuntimeOwners(ns *Namespace) {
	for service, ports := range ns.HAProxyRuntime {
		for port, backend := range ports {
			if backend == nil || cleanRuntimeBackend(backend) {
				delete(ports, port)
			}
		}
		if len(ports) == 0 {
			delete(ns.HAProxyRuntime, service)
		}
	}
	for service, ports := range ns.HAProxyRuntimeStandalone {
		for port, names := range ports {
			for name, backend := range names {
				if backend == nil || cleanRuntimeBackend(backend) {
					delete(names, name)
				}
			}
			if len(names) == 0 {
				delete(ports, port)
			}
		}
		if len(ports) == 0 {
			delete(ns.HAProxyRuntimeStandalone, service)
		}
	}
}
