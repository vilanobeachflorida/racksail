package auth

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

type everyHost struct{}

func (everyHost) PanelHost(context.Context, string) (PanelHost, bool, error) {
	return PanelHost{Owner: store.ResellerScope("rsl_1"), Brand: "Brightweb"}, true, nil
}

// The panel's own name is never someone else's, whatever a module says.
func TestExceptOwn(t *testing.T) {
	ctx := context.Background()
	hosts := ExceptOwn(everyHost{}, "Server.Example.net.")
	for _, own := range []string{"server.example.net", "SERVER.example.net:8443", "server.example.net."} {
		if _, ok, err := hosts.PanelHost(ctx, own); ok || err != nil {
			t.Errorf("%s is someone else's: %v", own, err)
		}
	}
	if got, ok, _ := hosts.PanelHost(ctx, "panel.brightweb.example"); !ok || got.Brand != "Brightweb" {
		t.Errorf("another name = %+v, %v", got, ok)
	}
	if ExceptOwn(nil, "server.example.net") != nil {
		t.Error("no hosts became some")
	}
	if _, ok := ExceptOwn(everyHost{}, "").(everyHost); !ok {
		t.Error("a panel without a name of its own changed the hosts")
	}
}
