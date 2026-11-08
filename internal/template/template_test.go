package template

import (
	"errors"
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    []Expr
		wantErr string
	}{
		{name: "none", in: "plain text"},
		{name: "one", in: "port {{ ports.api }}", want: []Expr{{Name: "ports.api", Start: 5, End: 20}}},
		{name: "tight", in: "{{env.slug}}", want: []Expr{{Name: "env.slug", Start: 0, End: 12}}},
		{name: "two", in: "{{ a.b }}-{{ c }}", want: []Expr{{Name: "a.b", Start: 0, End: 9}, {Name: "c", Start: 10, End: 17}}},
		{name: "literal skipped", in: `{{ "{{" }} x {{ y.z }}`, want: []Expr{{Name: "y.z", Start: 13, End: 22}}},
		{name: "literal with braces", in: `{{ "}}" }}`},
		{name: "unclosed", in: "a {{ ports.api", wantErr: `malformed template: unclosed "{{"`},
		{name: "empty", in: "{{ }}", wantErr: `malformed template: empty "{{ }}"`},
		{name: "spaces in name", in: "{{ ports api }}", wantErr: `malformed template: "ports api" is not a name such as ports.api`},
		{name: "pipe", in: "{{ ports.api | x }}", wantErr: `malformed template: "ports.api | x" is not a name such as ports.api`},
		{name: "unterminated literal", in: `{{ "abc }}`, wantErr: "malformed template: unterminated string literal"},
		{name: "literal without close", in: `{{ "x" `, wantErr: `malformed template: expected "}}" after string literal`},
		{name: "lone closer is text", in: "a }} b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.in)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("Parse(%q) error = %v, want %q", tt.in, err, tt.wantErr)
				}
				var se *SyntaxError
				if !errors.As(err, &se) {
					t.Fatalf("error %T is not *SyntaxError", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(%q) error = %v", tt.in, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Parse(%q) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}

func TestRender(t *testing.T) {
	vars := map[string]string{"ports.api": "41230", "env.slug": "k7mq", "services.redis.host": "127.0.0.1"}
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr string
	}{
		{name: "no placeholders", in: "go run ./cmd/api", want: "go run ./cmd/api"},
		{name: "one", in: "-p {{ ports.api }}", want: "-p 41230"},
		{name: "several", in: "{{ services.redis.host }}:{{ports.api}}/{{ env.slug }}", want: "127.0.0.1:41230/k7mq"},
		{name: "literal escape", in: `{{ "{{" }} env.slug }}`, want: "{{ env.slug }}"},
		{name: "unknown", in: "{{ ports.web }}", wantErr: `unknown template name "ports.web"`},
		{name: "malformed", in: "{{ ports.api", wantErr: `malformed template: unclosed "{{"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Render(tt.in, vars)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("Render(%q) error = %v, want %q", tt.in, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Render(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestValidName(t *testing.T) {
	for name, want := range map[string]bool{
		"ports.api": true, "secrets.STRIPE_KEY": true, "route": true, "data.pg-data.url": true,
		"": false, "a..b": false, ".a": false, "1a": false, "a.1b": true, "a b": false, "a.b.": false,
	} {
		if got := ValidName(name); got != want {
			t.Errorf("ValidName(%q) = %v, want %v", name, got, want)
		}
	}
}
