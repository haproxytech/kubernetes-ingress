package rules

import (
	"errors"
	"fmt"

	"github.com/haproxytech/client-native/v6/models"

	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy/api"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
)

type RequestRedirect struct {
	Host         string
	RedirectCode int64
	RedirectPort int
	SSLRequest   bool
	SSLRedirect  bool
}

func (r RequestRedirect) GetType() Type {
	return REQ_REDIRECT
}

func (r RequestRedirect) Create(client api.HAProxyClient, frontend *models.Frontend, ingressACL string) error {
	if frontend.Mode == "tcp" {
		return errors.New("request redirection cannot be configured in TCP mode")
	}
	var rule string
	if r.SSLRedirect {
		// 443 is implied by https: an explicit port makes a second URL for the same page.
		port := ""
		if r.RedirectPort != 443 {
			port = fmt.Sprintf(":%d", r.RedirectPort)
		}
		// The client port is dropped: it names the HTTP listener, not the HTTPS one.
		rule = fmt.Sprintf("https://%%[hdr(host),field(1,:)]%s%%[capture.req.uri]", port)
	} else {
		scheme := "http"
		if r.SSLRequest {
			scheme = "https"
		}
		rule = fmt.Sprintf(scheme+"://%s%%[capture.req.uri]", r.Host)
	}
	httpRule := models.HTTPRequestRule{
		Type:       "redirect",
		RedirCode:  utils.PtrInt64(r.RedirectCode),
		RedirValue: rule,
		RedirType:  "location",
	}
	return client.FrontendHTTPRequestRuleCreate(0, frontend.Name, httpRule, ingressACL)
}
