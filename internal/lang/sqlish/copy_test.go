package sqlish

import "testing"

func TestClientCopy(t *testing.T) {
	cases := map[string]string{
		"COPY t FROM STDIN": "STDIN",
		"copy t from stdin": "STDIN",
		"COPY public.t (a, b) FROM STDIN WITH (FORMAT csv)":    "STDIN",
		"/* load */ COPY t FROM\n  stdin":                      "STDIN",
		"-- dump\nCOPY t FROM STDIN;":                          "STDIN",
		`COPY "from" FROM STDIN`:                               "STDIN",
		"COPY BINARY t FROM STDIN":                             "STDIN",
		"COPY t TO STDOUT":                                     "STDOUT",
		"COPY (SELECT a FROM t) TO STDOUT":                     "STDOUT",
		"COPY (SELECT a FROM stdin) TO STDOUT WITH CSV HEADER": "STDOUT",
		"COPY t FROM '/tmp/t.csv'":                             "",
		"COPY t FROM 'stdin'":                                  "",
		`COPY t FROM "stdin"`:                                  "",
		"COPY t TO '/tmp/t.csv'":                               "",
		"COPY t FROM PROGRAM 'cat stdin'":                      "",
		"COPY (SELECT 'FROM STDIN') TO '/tmp/x'":               "",
		"SELECT 'COPY t FROM STDIN'":                           "",
		"-- COPY t FROM STDIN\nSELECT 1":                       "",
		"SELECT * FROM stdin":                                  "",
		"COPY t":                                               "",
		"":                                                     "",
	}
	for in, want := range cases {
		if got := Postgres.ClientCopy(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func FuzzClientCopy(f *testing.F) {
	for _, s := range []string{"COPY t FROM STDIN", "COPY (SELECT 1) TO STDOUT", "COPY t FROM", "COPY (", "COPY ' FROM STDIN"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if got := Postgres.ClientCopy(in); got != "" && Postgres.Classify(in).Verb != "COPY" {
			t.Fatalf("%q: %s outside a COPY", in, got)
		}
	})
}
