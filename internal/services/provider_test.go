package services

import (
	"net/http"
	"net/url"
	"testing"
)

func TestResolvedProviderAddress(t *testing.T) {
	for _, a := range []string{"127.0.0.1:443", "[::ffff:127.0.0.1]:443", "10.0.0.5:80", "169.254.169.254:80", "[::1]:443", "[64:ff9b::7f00:1]:443"} {
		if providerAddress("tcp", a, nil) == nil {
			t.Fatal(a)
		}
	}
	if providerAddress("tcp", "8.8.8.8:443", nil) != nil {
		t.Fatal("blocked public IP")
	}
	via := []*http.Request{{URL: &url.URL{Scheme: "https", Host: "provider.example"}}}
	for _, u := range []string{"https://different.example/", "http://provider.example/"} {
		dest, _ := url.Parse(u)
		if providerClient.CheckRedirect(&http.Request{URL: dest}, via) == nil {
			t.Fatal(u)
		}
	}
}
