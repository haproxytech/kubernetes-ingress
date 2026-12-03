package status

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/haproxytech/kubernetes-ingress/pkg/haproxy"
	"github.com/haproxytech/kubernetes-ingress/pkg/ingress"
	"github.com/haproxytech/kubernetes-ingress/pkg/store"
	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
)

// storeWithIngress returns a store holding one ingress of the given class, and the ingress
// itself. The class resource is declared with the controller of this project suffixed by
// "haproxy", which is what --ingress.class=haproxy matches on.
func storeWithIngress(class string, controller string, addresses []string) (store.K8s, *store.Ingress) {
	k := store.NewK8sStore(utils.OSArgs{})
	k.IngressClasses[class] = &store.IngressClass{Name: class, Controller: controller, Status: store.ADDED}
	ns := k.GetNamespace("ns")
	ing := &store.Ingress{
		IngressCore: store.IngressCore{Namespace: "ns", Name: "app", Class: class},
		Status:      store.ADDED,
		Addresses:   addresses,
	}
	ns.Ingresses[ing.Name] = ing
	k.PublishServiceAddresses = []string{"192.168.1.1"}
	return k, ing
}

// TestQueuedIngressGetsThePublishAddresses is the fix: an ingress queued by the
// reconciliation, outside of a full sweep, used to reach UpdateStatus with whatever the
// conversion had read off the live object - so a freshly created ingress published the empty
// status it already had, until the next publish service event.
func TestQueuedIngressGetsThePublishAddresses(t *testing.T) {
	k, ing := storeWithIngress("haproxy", "haproxy.org/ingress-controller/haproxy", nil)
	m := New(nil, "haproxy", false, true)
	m.AddIngress(ingress.New(ing, "haproxy", false, nil))

	require.False(t, k.UpdateAllIngresses, "the point is the queued path, not the sweep")
	require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))

	require.Equal(t, k.PublishServiceAddresses, ing.Addresses,
		"a queued ingress must be given the addresses to publish, not the ones it already carried")
}

// TestQueuedIngressAlreadyRightIsLeftAlone pins the other half of the resolution: an ingress
// whose recorded addresses are already the ones to publish is dropped before any API call.
func TestQueuedIngressAlreadyRightIsLeftAlone(t *testing.T) {
	k, ing := storeWithIngress("haproxy", "haproxy.org/ingress-controller/haproxy", []string{"192.168.1.1"})
	m := New(nil, "haproxy", false, true)
	m.AddIngress(ingress.New(ing, "haproxy", false, nil))

	require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))

	require.Equal(t, []string{"192.168.1.1"}, ing.Addresses)
}

// TestSweepResolvesTheIngressesOfRelevantNamespacesOnly covers the other entry: a publish
// service event sets UpdateAllIngresses, and the sweep then rebuilds the list from the store
// rather than from what the reconciliation queued. Namespaces the controller does not watch
// are out of it - their ingresses are none of its business, and it holds no route for them.
func TestSweepResolvesTheIngressesOfRelevantNamespacesOnly(t *testing.T) {
	k, watched := storeWithIngress("haproxy", "haproxy.org/ingress-controller/haproxy", nil)
	other := k.GetNamespace("unwatched")
	other.Relevant = false
	ignored := &store.Ingress{
		IngressCore: store.IngressCore{Namespace: other.Name, Name: "app", Class: "haproxy"},
		Status:      store.ADDED,
	}
	other.Ingresses[ignored.Name] = ignored

	k.UpdateAllIngresses = true
	m := New(nil, "haproxy", false, true)
	require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))

	require.Equal(t, k.PublishServiceAddresses, watched.Addresses)
	require.Nil(t, ignored.Addresses, "an ingress of a namespace the controller does not watch must be left alone")
}

// TestUpdateEmptiesItsQueue pins that a queued ingress is consumed, not kept: the queue is what
// one reconciliation asked to publish. Were it kept, every later sync would resolve and publish
// it again for as long as the controller lives.
func TestUpdateEmptiesItsQueue(t *testing.T) {
	k, ing := storeWithIngress("haproxy", "haproxy.org/ingress-controller/haproxy", nil)
	m := New(nil, "haproxy", false, true)
	m.AddIngress(ingress.New(ing, "haproxy", false, nil))

	require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))
	require.Equal(t, k.PublishServiceAddresses, ing.Addresses)

	// Whatever happens to the ingress afterwards, an Update nobody asked anything of must not
	// touch it again.
	ing.Addresses = nil
	require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))
	require.Nil(t, ing.Addresses, "the ingress was consumed by the first Update, nothing must resolve it again")
}

// TestIngressWhichNoLongerQualifiesIsMarked covers the branch kept on purpose: an ingress
// still carrying our addresses while its class no longer points at us is recorded with an
// empty one. That is what makes it visible - in the status and in the debug line - rather
// than leaving a stale address behind.
func TestIngressWhichNoLongerQualifiesIsMarked(t *testing.T) {
	k, ing := storeWithIngress("shared", "example.com/other-controller", []string{"192.168.1.1"})
	m := New(nil, "haproxy", false, true)
	m.AddIngress(ingress.New(ing, "haproxy", false, nil))

	require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))

	require.Equal(t, []string{""}, ing.Addresses,
		"an ingress which had our addresses and no longer qualifies must be marked, not left as it was")
}

// publishingManager returns a manager writing to a fake client, with the worker not
// started: the tests drain the queue themselves, so nothing depends on timing.
func publishingManager(resource *store.Ingress) (*UpdateStatusManagerImpl, *fake.Clientset) {
	resource.APIVersion = "networking.k8s.io/v1"
	client := fake.NewClientset(&networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Namespace: resource.Namespace, Name: resource.Name},
	})
	return &UpdateStatusManagerImpl{
		client:       client,
		ingressClass: "haproxy",
		pending:      map[k8stypes.NamespacedName]*ingress.Ingress{},
	}, client
}

// TestOneWritePerIngressCarriesTheLatestAddresses covers the queue: two address changes
// before the worker runs must be a single write, of the second set. Two writes would
// otherwise be sent, and whichever finished last would decide the cluster status.
func TestOneWritePerIngressCarriesTheLatestAddresses(t *testing.T) {
	k, resource := storeWithIngress("haproxy", "haproxy.org/ingress-controller/haproxy", nil)
	m, client := publishingManager(resource)

	for _, addresses := range [][]string{{"192.0.2.1"}, {"192.0.2.2"}} {
		k.PublishServiceAddresses = addresses
		m.AddIngress(ingress.New(resource, "haproxy", false, nil))
		require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))
	}
	require.Len(t, m.pending, 1, "both changes concern the same ingress, so only one write is due")

	// The store keeps moving while the write waits: it must publish the queued snapshot.
	resource.Addresses = []string{"203.0.113.9"}

	m.publish()

	got, err := client.NetworkingV1().Ingresses("ns").Get(context.Background(), "app", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []networkingv1.IngressLoadBalancerIngress{{IP: "192.0.2.2"}}, got.Status.LoadBalancer.Ingress)

	writes := 0
	for _, action := range client.Actions() {
		if action.GetVerb() == "update" {
			writes++
		}
	}
	require.Equal(t, 1, writes, "a coalesced change must be written once, not once per update")
	require.Empty(t, m.pending, "a write which succeeded must not be queued again")
}

// TestDeletedIngressIsNotRetriedForever pins the way out of the queue for an ingress which
// disappeared before its status could be written.
func TestDeletedIngressIsNotRetriedForever(t *testing.T) {
	k, resource := storeWithIngress("haproxy", "haproxy.org/ingress-controller/haproxy", nil)
	m, client := publishingManager(resource)

	k.PublishServiceAddresses = []string{"192.0.2.1"}
	m.AddIngress(ingress.New(resource, "haproxy", false, nil))
	require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))

	require.NoError(t, client.NetworkingV1().Ingresses("ns").Delete(context.Background(), "app", metav1.DeleteOptions{}))

	m.publish()

	require.Empty(t, m.pending, "an ingress which no longer exists must not be retried")
}

// TestFailedWriteIsRetriedUnlessANewerSnapshotIsQueued pins both halves of the retry rule:
// a failure stays queued, but it does not replace a snapshot queued while it was in flight.
func TestFailedWriteIsRetriedUnlessANewerSnapshotIsQueued(t *testing.T) {
	k, resource := storeWithIngress("haproxy", "haproxy.org/ingress-controller/haproxy", nil)
	m, client := publishingManager(resource)

	k.PublishServiceAddresses = []string{"192.0.2.1"}
	m.AddIngress(ingress.New(resource, "haproxy", false, nil))
	require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))

	failed := false
	client.PrependReactor("update", "ingresses", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failed {
			return false, nil, nil
		}
		failed = true
		// A newer snapshot arrives while this write is in flight.
		k.PublishServiceAddresses = []string{"192.0.2.2"}
		m.AddIngress(ingress.New(resource, "haproxy", false, nil))
		require.NoError(t, m.Update(k, haproxy.HAProxy{}, nil))
		return true, nil, errors.New("write refused")
	})

	m.publish()

	queued, ok := m.pending[k8stypes.NamespacedName{Namespace: "ns", Name: "app"}]
	require.True(t, ok, "a write which failed must be retried")
	require.Equal(t, []string{"192.0.2.2"}, queued.GetAddresses(), "the retry must not bring the older snapshot back")

	m.publish()

	got, err := client.NetworkingV1().Ingresses("ns").Get(context.Background(), "app", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []networkingv1.IngressLoadBalancerIngress{{IP: "192.0.2.2"}}, got.Status.LoadBalancer.Ingress)
}
