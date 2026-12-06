package redact

import "testing"

func TestText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"postgres://app:s3cret@db:5432/x", "postgres://app:[redacted]@db:5432/x"},
		{"host=db password=p4ss user=app", "host=db password=[redacted] user=app"},
		{"host=db password='p 4ss' user=app", "host=db password=[redacted] user=app"},
		{"PWD = x", "PWD = [redacted]"},
		// A key that ends in a secret word is matched though "_" is a word character.
		{"SOURCE_PASSWORD=x", "SOURCE_PASSWORD=[redacted]"},
		{"master_password = 'x'", "master_password = [redacted]"},
		{"access_token=abc&x=1", "access_token=[redacted]&x=1"},
		{"user=app host=db", "user=app host=db"},
	}
	for _, c := range cases {
		if got := Text(c.in); got != c.want {
			t.Errorf("Text(%q) = %q, want %q", c.in, got, c.want)
		}
		if Has(c.in) != (c.in != c.want) {
			t.Errorf("Has(%q) = %v", c.in, Has(c.in))
		}
	}
}
