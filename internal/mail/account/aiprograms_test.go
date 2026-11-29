package account

import (
	"context"
	"testing"
)

// The account shows the address AI programs connect to, and whether the
// domain owner allows it.
func TestAIPrograms(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn(address, password)
	v, code := e.me(cookie)
	if code != 200 || !v.AIPrograms.Allowed || v.AIPrograms.URL != "https://"+host+"/mcp" {
		t.Fatalf("%d %+v", code, v.AIPrograms)
	}
	e.cfg.Domains[0].NoMCP = true
	if err := e.srv.Load(context.Background(), e.cfg); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.me(cookie); v.AIPrograms.Allowed {
		t.Fatal("still allowed with the domain switched off")
	}
}
