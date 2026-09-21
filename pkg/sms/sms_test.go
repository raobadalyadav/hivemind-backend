package sms

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSend_PostsFormWithBasicAuth(t *testing.T) {
	var got url_
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		r.ParseForm()
		got = url_{r.URL.Path, u, p, r.PostForm.Get("To"), r.PostForm.Get("From"), r.PostForm.Get("Body")}
		w.WriteHeader(201)
	}))
	defer srv.Close()
	c := NewClient("AC123", "tok", "+15550001111")
	c.baseURL = srv.URL
	if err := c.Send(context.Background(), "+919999999999", "SOS from Asha"); err != nil {
		t.Fatal(err)
	}
	if got.path != "/2010-04-01/Accounts/AC123/Messages.json" || got.user != "AC123" || got.pass != "tok" || got.to != "+919999999999" || got.from != "+15550001111" || got.body != "SOS from Asha" {
		t.Fatalf("request: %+v", got)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(400); w.Write([]byte("invalid number")) }))
	defer bad.Close()
	c.baseURL = bad.URL
	if err := c.Send(context.Background(), "x", "y"); err == nil {
		t.Fatal("a provider error must surface")
	}
}

type url_ struct{ path, user, pass, to, from, body string }
