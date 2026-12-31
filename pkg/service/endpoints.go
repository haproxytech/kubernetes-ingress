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

package service

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/haproxytech/client-native/v6/models"

	"github.com/haproxytech/kubernetes-ingress/pkg/annotations"
	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/api"
	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/instance"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
)

// externalNameServer is the one server of a DNS backend; renames edit it in place.
const externalNameServer = "SRV_1"

// HandleHAProxySrvs handles servers for one service/port's actual HAProxy backend.
func (s *Service) HandleHAProxySrvs(k8s store.K8s, client api.HAProxyClient) {
	backend, err := s.getRuntimeBackend(k8s)
	if err != nil {
		if s.backend != nil && s.backend.Name == store.DefaultLocalBackend {
			return
		}
		logger.Warningf("Ingress '%s/%s': %s", s.resource.Namespace, s.resource.Name, err)
		s.reconcileUntrackedServers(k8s, client, nil)
		return
	}
	backend.Name = s.backend.Name
	for _, name := range []string{"scale-server-slots", "server-slots", "servers-increment"} {
		if annotations.String(name, s.annotations...) != "" {
			utils.Once("deprecation-"+name, func() {
				logger.Warningf("DEPRECATED: backend '%s': annotation [%s] is ignored, servers are added through the runtime API", s.backend.Name, name)
			})
		}
	}
	if s.resource.DNS == "" {
		s.scaleHAProxySrvs(backend)
	} else {
		if current, _ := client.BackendServerGet(externalNameServer, s.backend.Name); current != nil {
			srv := backend.HAProxySrvs[externalNameServer]
			changed := current.Address != srv.Address || current.Port == nil || *current.Port != srv.Port
			instance.ReloadIf(changed, "backend '%s': external name target changed", s.backend.Name)
		}
		s.cancelExternalNameRemoval(k8s, client)
	}
	for _, srv := range backend.HAProxySrvs {
		if srv.Modified || s.newBackend || s.serversToEdit {
			s.updateHAProxySrv(client, *srv)
		}
	}
	s.reconcileUntrackedServers(k8s, client, backend)
	// Deleted tombstones are consumed by successful store cleanup, not before
	// commit: a failed transaction must retain the obligation to repair the file.
}

func (s *Service) scaleHAProxySrvs(backend *store.RuntimeBackend) {
	if backend.HAProxySrvs == nil {
		backend.HAProxySrvs = make(map[string]*store.HAProxySrv)
	}
	for _, runtimeEndpoint := range store.SortedRuntimeEndpoints(backend.Endpoints) {
		name := runtimeEndpoint.ComputeServerName()
		backend.HAProxySrvs[name] = &store.HAProxySrv{
			Name: name, Address: runtimeEndpoint.Address, Port: runtimeEndpoint.Port, Modified: true,
		}
	}
	backend.Endpoints = map[store.RuntimeEndpoint]struct{}{}
}

// reconcileUntrackedServers records removals before touching runtime, even if
// the process already lacks a server. The tombstone also owns file cleanup if
// this commit fails. DNS servers themselves stay on their existing DNS path;
// only their pending removals need a persistent runtime owner.
func (s *Service) reconcileUntrackedServers(k8s store.K8s, client api.HAProxyClient, desired *store.RuntimeBackend) {
	owner := desired
	if s.resource.DNS != "" || owner == nil {
		var err error
		owner, err = s.runtimeBackendOwner(k8s, false)
		if err != nil {
			logger.Error(err)
		}
	}
	ensureOwner := func() bool {
		if owner == nil {
			var err error
			owner, err = s.runtimeBackendOwner(k8s, true)
			if err != nil {
				logger.Error(err)
				return false
			}
		}
		if owner.HAProxySrvs == nil {
			owner.HAProxySrvs = map[string]*store.HAProxySrv{}
		}
		return true
	}
	servers, err := client.BackendServersGet(s.backend.Name)
	if err != nil {
		logger.Error(err)
	}
	for _, server := range servers {
		if server == nil {
			continue
		}
		if desired != nil {
			if _, tracked := desired.HAProxySrvs[server.Name]; tracked {
				continue
			}
		}
		if !ensureOwner() {
			continue
		}
		if owner.HAProxySrvs[server.Name] == nil {
			owner.HAProxySrvs[server.Name] = &store.HAProxySrv{Name: server.Name}
		}
		pending := owner.HAProxySrvs[server.Name]
		pending.Address, pending.Port, pending.Modified = "", 1, true
	}
	if owner == nil {
		return
	}
	if owner != desired {
		for name, server := range owner.HAProxySrvs {
			if desired != nil {
				if _, wanted := desired.HAProxySrvs[name]; wanted {
					continue
				}
			}
			server.Address, server.Port, server.Modified = "", 1, true
		}
	}
	if err := client.DeleteMaintServers(owner); err != nil {
		logger.Error(err)
		owner.DynUpdateFailed = true
	}
	if owner.DynUpdateFailed {
		instance.Reload("backend '%s': runtime convergence failed", owner.Name)
	}
}

// A returning ExternalName must cancel the persistent tombstone without turning
// its DNS server into a pod-endpoint owner. Re-enable an existing same-target
// server; a missing process server or hostname change still requires a reload.
func (s *Service) cancelExternalNameRemoval(k8s store.K8s, client api.HAProxyClient) {
	owner, err := s.runtimeBackendOwner(k8s, false)
	if err != nil || owner == nil {
		return
	}
	if _, pending := owner.HAProxySrvs[externalNameServer]; !pending {
		return
	}
	delete(owner.HAProxySrvs, externalNameServer)
	current, _ := client.BackendServerGet(externalNameServer, s.backend.Name)
	if current == nil || current.Address != s.resource.DNS {
		owner.DynUpdateFailed = true
		instance.Reload("backend '%s': restoring an external name target", s.backend.Name)
		return
	}
	state, err := client.BackendServerRuntimeGet(s.backend.Name, externalNameServer)
	if err == nil && state != nil {
		if state.AdminState == "ready" {
			return
		}
		err = client.BackendServerRuntimeEnable(s.backend.Name, externalNameServer)
		if err == nil {
			return
		}
	}
	owner.DynUpdateFailed = true
	instance.Reload("backend '%s': restoring an external name server", s.backend.Name)
}

// updateHAProxySrv creates or updates the in-memory configuration model.
func (s *Service) updateHAProxySrv(client api.HAProxyClient, srvSlot store.HAProxySrv) {
	srv := models.Server{
		Name: srvSlot.Name, Port: utils.PtrInt64(1), Address: "127.0.0.1",
		ServerParams: models.ServerParams{Maintenance: "enabled"},
	}
	if s.backend.Cookie != nil && !s.backend.Cookie.Dynamic {
		srv.ServerParams.Cookie = srvSlot.Name
	}
	if srvSlot.Address != "" {
		srv.Address, srv.Port, srv.Maintenance = srvSlot.Address, utils.PtrInt64(srvSlot.Port), "disabled"
	}
	logger.Debugf("[CONFIG] [BACKEND] [SERVER] [UPDATE] backend %s: server %s address %s port %d maintenance %s", s.backend.Name, srv.Name, srv.Address, *srv.Port, srv.Maintenance)
	logger.Error(client.BackendServerCreateOrUpdate(s.backend.Name, srv))
}

func (s *Service) getRuntimeBackend(k8s store.K8s) (*store.RuntimeBackend, error) {
	if s.resource.DNS != "" {
		return s.getExternalNameEndpoints()
	}
	owner, err := s.runtimeBackendOwner(k8s, false)
	if err == nil && owner != nil {
		if s.resource.Status == store.ADDED || s.resource.Status == store.MODIFIED {
			owner.SetEndpoints(k8s.ServiceEndpoints(s.resource.Namespace, s.resource.Name)[s.path.SvcPortResolved.Name])
		}
		return owner, nil
	}
	if port := s.path.SvcPortResolved; port != nil {
		if _, available := k8s.ServiceEndpoints(s.resource.Namespace, s.resource.Name)[port.Name]; available {
			return s.runtimeBackendOwner(k8s, true)
		}
	}
	ns := k8s.Namespaces[s.resource.Namespace]
	if ns == nil || (ns.HAProxyRuntime[s.resource.Name] == nil && ns.HAProxyRuntimeStandalone[s.resource.Name] == nil) {
		return nil, errors.New("no available endpoints")
	}
	if s.path.SvcPortString != "" {
		return nil, fmt.Errorf("no matching endpoints for port '%s'", s.path.SvcPortString)
	}
	return nil, fmt.Errorf("no matching endpoints for port '%d'", s.path.SvcPortInt)
}

func (s *Service) getExternalNameEndpoints() (endpoints *store.RuntimeBackend, err error) {
	logger.Tracef("Configuring service '%s', of type ExternalName", s.resource.Name)
	var port int64
	for _, sp := range s.resource.Ports {
		if sp.Name == s.path.SvcPortString || sp.Port == s.path.SvcPortInt {
			port = sp.Port
		}
	}
	if port == 0 {
		ingressPort := s.path.SvcPortString
		if s.path.SvcPortInt != 0 {
			ingressPort = strconv.FormatInt(s.path.SvcPortInt, 10)
		}
		return nil, fmt.Errorf("service '%s': service port '%s' not found", s.resource.Name, ingressPort)
	}
	endpoints = &store.RuntimeBackend{HAProxySrvs: map[string]*store.HAProxySrv{
		externalNameServer: {Name: externalNameServer, Address: s.resource.DNS, Port: port, Modified: true},
	}}
	return endpoints, nil
}
