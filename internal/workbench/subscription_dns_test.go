package workbench

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// A host download of any subscription resolves with the mainland resolvers,
// not with the node DNS the user set, which the core keeps using.
func TestHostDownloadsIgnoreTheNodeDNSSetting(t *testing.T) {
	s := testServer(t)
	custom := []string{"https://9.9.9.9/dns-query"}
	if err := cage.SaveDNSOptions(s.configPath, cage.NewDNSOptions(nil, custom, true)); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil || !slices.Equal(cfg.BootstrapEndpoints(), custom) {
		t.Fatal(cfg.BootstrapEndpoints(), err)
	}
	client, err := s.subscriptionClient(true)
	if err != nil {
		t.Fatal(err)
	}
	servers := reflect.ValueOf(client.Transport).FieldByName("resolvers")
	var got []string
	for i := range servers.Len() {
		got = append(got, servers.Index(i).String())
	}
	if !slices.Equal(got, managedproxy.MainlandDNSURLs()) {
		t.Fatalf("host downloads use %v", got)
	}
	// Through the applied node: that node's side resolves the name
	// (cage.NewEgress), not this client's resolvers.
	client, err = s.subscriptionClient(false)
	if err != nil {
		t.Fatal(err)
	}
	if transport, ok := client.Transport.(*http.Transport); !ok || transport.DialContext == nil {
		t.Fatalf("%T", client.Transport)
	}
}
