package status

import (
	"sync"
	"time"

	"github.com/haproxytech/kubernetes-ingress/pkg/annotations"
	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy"
	"github.com/haproxytech/kubernetes-ingress/pkg/ingress"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
	k8serror "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// publishInterval bounds how long a status write waits in the queue. It paces retries too.
const publishInterval = time.Second

var logger = utils.GetLogger()

type UpdateStatusManager interface {
	AddIngress(ingress *ingress.Ingress)
	Update(k store.K8s, h haproxy.HAProxy, a annotations.Annotations) (err error)
}

type UpdateStatusManagerImpl struct {
	client                     kubernetes.Interface
	ingressClass               string
	updateIngresses            []*ingress.Ingress
	emptyIngressClass          bool
	disableIngressStatusUpdate bool

	// What each ingress must publish, by namespace/name.
	// A single worker drains it, so writes land one at a time and in queue order.
	// A newer snapshot of an ingress replaces the one still waiting, which coalesces bursts.
	pending map[types.NamespacedName]*ingress.Ingress
	mu      sync.Mutex
}

func New(client *kubernetes.Clientset, ingressClass string, emptyIngressClass bool, disableIngressStatusUpdate bool) UpdateStatusManager {
	m := &UpdateStatusManagerImpl{
		client:                     client,
		ingressClass:               ingressClass,
		emptyIngressClass:          emptyIngressClass,
		disableIngressStatusUpdate: disableIngressStatusUpdate,
		pending:                    map[types.NamespacedName]*ingress.Ingress{},
	}
	if !disableIngressStatusUpdate {
		go m.publishLoop()
	}
	return m
}

func (m *UpdateStatusManagerImpl) AddIngress(ingress *ingress.Ingress) {
	m.updateIngresses = append(m.updateIngresses, ingress)
}

// Update returns no error on purpose: it only queues what has to be published. The worker
// does the API calls, and logs and retries their failures itself.
func (m *UpdateStatusManagerImpl) Update(k store.K8s, h haproxy.HAProxy, a annotations.Annotations) error {
	ingresses := m.updateIngresses

	if k.UpdateAllIngresses {
		ingresses = nil
		for _, namespace := range k.Namespaces {
			if !namespace.Relevant {
				continue
			}

			for _, ingResource := range namespace.Ingresses {
				i := ingress.New(ingResource, m.ingressClass, m.emptyIngressClass, a)
				ingresses = append(ingresses, i)
			}
		}
	}

	ingressesToUpdate := []*ingress.Ingress{}

	for _, ing := range ingresses {
		if ing == nil {
			continue
		}
		supported := ing.Supported(k)

		if (!supported && (len(ing.GetAddresses()) == 0 ||
			!utils.EqualSliceStringsWithoutOrder(k.PublishServiceAddresses, ing.GetAddresses()))) ||
			(supported && utils.EqualSliceStringsWithoutOrder(k.PublishServiceAddresses, ing.GetAddresses())) {
			continue
		}

		if supported {
			ing.SetAddresses(k.PublishServiceAddresses)
		} else {
			ing.SetAddresses([]string{""})
		}
		ingNamespacedName := ing.GetNamespacedName()
		logger.Debugf("new ingress status ip address of '%s/%s' will be %+v", ingNamespacedName.Namespace, ingNamespacedName.Name, ing.GetAddresses())

		ingressesToUpdate = append(ingressesToUpdate, ing)
	}

	if len(ingressesToUpdate) > 0 && !m.disableIngressStatusUpdate {
		m.mu.Lock()
		for _, ing := range ingressesToUpdate {
			m.pending[ing.GetNamespacedName()] = ing.StatusSnapshot()
		}
		m.mu.Unlock()
	}

	// UpdateAllIngresses is not reset here: this store is a copy, handlers receiving it by
	// value, so the assignment was a no-op and every sync took the sweep branch. K8s.Clean()
	// consumes it, with the Status fields it belongs with.
	m.updateIngresses = nil
	return nil
}

// publishLoop drains the queue on a timer.
func (m *UpdateStatusManagerImpl) publishLoop() {
	ticker := time.NewTicker(publishInterval)
	defer ticker.Stop()
	for range ticker.C {
		m.publish()
	}
}

// publish takes the queue and writes each entry. A failed write goes back for the next
// tick, unless a newer snapshot of that ingress arrived while it was in flight.
func (m *UpdateStatusManagerImpl) publish() {
	m.mu.Lock()
	batch := m.pending
	m.pending = map[types.NamespacedName]*ingress.Ingress{}
	m.mu.Unlock()

	for key, ing := range batch {
		err := ing.UpdateStatus(m.client, m.disableIngressStatusUpdate)
		if err == nil {
			continue
		}
		logger.Error(err)
		// Keeping on retrying a deleted ingress would go on forever
		if k8serror.IsNotFound(err) {
			continue
		}
		m.mu.Lock()
		if _, replaced := m.pending[key]; !replaced {
			m.pending[key] = ing
		}
		m.mu.Unlock()
	}
}
