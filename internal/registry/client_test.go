package registry

import "testing"

func TestNewClientValidatesHTTPUpstreams(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		want    string
		wantErr bool
	}{
		{name: "http", baseURL: "http://registry.example", want: "http://registry.example"},
		{name: "https trailing slash", baseURL: "https://registry.example/", want: "https://registry.example"},
		{name: "surrounding spaces", baseURL: "  https://registry.example  ", want: "https://registry.example"},
		{name: "ftp scheme", baseURL: "ftp://registry.example", wantErr: true},
		{name: "missing scheme", baseURL: "registry.example", wantErr: true},
		{name: "missing host", baseURL: "https://", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, err := NewClient(test.baseURL)
			if test.wantErr {
				if err == nil {
					t.Fatalf("expected upstream %q to be rejected", test.baseURL)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := client.BaseURL(); got != test.want {
				t.Fatalf("baseURL=%q, want %q", got, test.want)
			}
		})
	}
}
