package sqlish

import (
	"strings"
	"testing"
)

const benchScript = `-- monthly totals
WITH m AS (SELECT date_trunc('month', at) AS month, sum(total) AS total FROM "orders" WHERE note <> 'it''s; fine' GROUP BY 1)
SELECT * FROM m /* ; */ ORDER BY 1;
UPDATE customers SET name = $q$a;b$q$ WHERE id IN (1, 2, 3);
CREATE USER app PASSWORD 'secret';
`

func BenchmarkSplit(b *testing.B) {
	script := strings.Repeat(benchScript, 200)
	b.SetBytes(int64(len(script)))
	for b.Loop() {
		Postgres.Split(script)
	}
}

func BenchmarkClassify(b *testing.B) {
	for b.Loop() {
		for _, sp := range Postgres.Split(benchScript) {
			Postgres.Classify(benchScript[sp.Start:sp.End])
		}
	}
}

func BenchmarkRedact(b *testing.B) {
	for b.Loop() {
		Postgres.Redact(benchScript)
	}
}
