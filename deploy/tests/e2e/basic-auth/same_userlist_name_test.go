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

//go:build e2e_parallel

package basicauth

import (
	"net/http"
	"os/exec"

	"github.com/haproxytech/kubernetes-ingress/deploy/tests/e2e"
)

type namespaceData struct {
	Namespace string
}

type protectedIngress struct {
	IngressName string
	Host        string
	User        string
}

// Both Ingresses join to the same "<namespace>-<name>" string.
func (suite *HTTPBasicAuthSuite) Test_BasicAuth_SameJoinedName() {
	ns := suite.test.GetNS()
	otherNS := namespaceData{Namespace: ns + "-prod"}
	first := protectedIngress{IngressName: "prod-web", Host: ns + "-first.test", User: "first"}
	second := protectedIngress{IngressName: "web", Host: ns + "-second.test", User: "second"}

	suite.Require().NoError(suite.test.Apply("config/namespace.yaml.tmpl", ns, otherNS))
	suite.test.AddTearDown(func() error {
		return exec.Command("kubectl", "delete", "namespace", otherNS.Namespace).Run()
	})
	suite.Require().NoError(suite.test.Apply("config/same-userlist-name.yaml.tmpl", ns, first))
	suite.Require().NoError(suite.test.Apply("config/same-userlist-name.yaml.tmpl", otherNS.Namespace, second))

	status := func(host, user string, want int) func() bool {
		return func() bool {
			client, err := e2e.NewHTTPClient(host)
			suite.Require().NoError(err)
			client.Req.SetBasicAuth(user, "password")
			res, cls, err := client.Do()
			if err != nil {
				suite.T().Logf("Connection ERROR: %s", err.Error())
				return false
			}
			defer cls()
			return res.StatusCode == want
		}
	}
	// Check the second Ingress first: it proves the controller processed both.
	suite.Require().Eventually(status(second.Host, second.User, http.StatusOK), e2e.WaitDuration, e2e.TickDuration)
	suite.Require().Eventually(status(first.Host, first.User, http.StatusOK), e2e.WaitDuration, e2e.TickDuration)
	suite.Require().Eventually(status(first.Host, second.User, http.StatusUnauthorized), e2e.WaitDuration, e2e.TickDuration)
	suite.Require().Eventually(status(second.Host, first.User, http.StatusUnauthorized), e2e.WaitDuration, e2e.TickDuration)
}
