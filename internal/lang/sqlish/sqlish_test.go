package sqlish

import (
	"slices"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/redact"
	"github.com/arunksoman/tessera/tile"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		name string
		d    Dialect
		in   string
		want []string
	}{
		{"simple", Postgres, "SELECT 1; SELECT 2", []string{"SELECT 1", "SELECT 2"}},
		{"trailing semicolon", Postgres, "SELECT 1;  \n", []string{"SELECT 1"}},
		{"semicolon in string", Postgres, "SELECT ';'; SELECT 2", []string{"SELECT ';'", "SELECT 2"}},
		{"doubled quote", Postgres, "SELECT 'a'';b'; SELECT 2", []string{"SELECT 'a'';b'", "SELECT 2"}},
		{"line comment", Postgres, "SELECT 1 -- ; no\n; SELECT 2", []string{"SELECT 1 -- ; no", "SELECT 2"}},
		{"block comment", Postgres, "SELECT /* ; */ 1; SELECT 2", []string{"SELECT /* ; */ 1", "SELECT 2"}},
		{"pg nested comment", Postgres, "SELECT /* a /* ; */ ; */ 1; SELECT 2", []string{"SELECT /* a /* ; */ ; */ 1", "SELECT 2"}},
		{"dollar quote", Postgres, "DO $$ BEGIN; END $$; SELECT 2", []string{"DO $$ BEGIN; END $$", "SELECT 2"}},
		{"tagged dollar quote", Postgres, "DO $a$ ; $$ ; $a$; SELECT 2", []string{"DO $a$ ; $$ ; $a$", "SELECT 2"}},
		{"dollar param is not a quote", Postgres, "SELECT $1; SELECT $2", []string{"SELECT $1", "SELECT $2"}},
		{"pg E string backslash", Postgres, `SELECT E'a\';b'; SELECT 2`, []string{`SELECT E'a\';b'`, "SELECT 2"}},
		{"pg unicode string", Postgres, `SELECT U&'a'';b'; SELECT 2`, []string{`SELECT U&'a'';b'`, "SELECT 2"}},
		{"pg plain string has no backslash escape", Postgres, `SELECT 'a\'; SELECT 2`, []string{`SELECT 'a\'`, "SELECT 2"}},
		{"pg quoted identifier", Postgres, `SELECT ";"; SELECT 2`, []string{`SELECT ";"`, "SELECT 2"}},
		{"mysql backslash escape", MySQL, `SELECT 'a\';b'; SELECT 2`, []string{`SELECT 'a\';b'`, "SELECT 2"}},
		{"mysql backtick", MySQL, "SELECT `;`; SELECT 2", []string{"SELECT `;`", "SELECT 2"}},
		{"mysql hash comment", MySQL, "SELECT 1 # ;\n; SELECT 2", []string{"SELECT 1 # ;", "SELECT 2"}},
		{"mysql comments do not nest", MySQL, "SELECT /* /* */ 1; SELECT 2", []string{"SELECT /* /* */ 1", "SELECT 2"}},
		{"mysql double dash needs space", MySQL, "SELECT 1--2; SELECT 2", []string{"SELECT 1--2", "SELECT 2"}},
		{"mysql executable comment stays whole", MySQL, "/*!50000 DROP TABLE t */; SELECT 2", []string{"/*!50000 DROP TABLE t */", "SELECT 2"}},
		{"sqlite bracket identifier", SQLite, "SELECT [a;b]; SELECT 2", []string{"SELECT [a;b]", "SELECT 2"}},
		{"sqlite backtick", SQLite, "SELECT `;`; SELECT 2", []string{"SELECT `;`", "SELECT 2"}},
		{"sqlite has no backslash escape", SQLite, `SELECT 'a\'; SELECT 2`, []string{`SELECT 'a\'`, "SELECT 2"}},
		{"sqlite hash is not a comment", SQLite, "SELECT 1 # 2; SELECT 2", []string{"SELECT 1 # 2", "SELECT 2"}},
		{"sqlite trigger body", SQLite, "CREATE TRIGGER t AFTER INSERT ON a BEGIN UPDATE a SET x = 1; DELETE FROM b; END; SELECT 2",
			[]string{"CREATE TRIGGER t AFTER INSERT ON a BEGIN UPDATE a SET x = 1; DELETE FROM b; END", "SELECT 2"}},
		{"sqlite temp trigger with case", SQLite, "create temp trigger t before delete on a begin select case when 1 then 2 end; end;\nSELECT 2",
			[]string{"create temp trigger t before delete on a begin select case when 1 then 2 end; end", "SELECT 2"}},
		{"sqlite trigger end on its own line", SQLite, "CREATE TRIGGER t AFTER UPDATE ON a\n BEGIN\n  UPDATE a SET x = 1;\n END\n;\nSELECT 2",
			[]string{"CREATE TRIGGER t AFTER UPDATE ON a\n BEGIN\n  UPDATE a SET x = 1;\n END", "SELECT 2"}},
		{"sqlite trigger without end runs on", SQLite, "CREATE TRIGGER t BEGIN SELECT 1; SELECT 2", []string{"CREATE TRIGGER t BEGIN SELECT 1; SELECT 2"}},
		{"sqlite begin is not a trigger", SQLite, "BEGIN; SELECT 1; END;", []string{"BEGIN", "SELECT 1", "END"}},
		{"pg has no trigger bodies", Postgres, "CREATE TRIGGER t BEGIN SELECT 1; END", []string{"CREATE TRIGGER t BEGIN SELECT 1", "END"}},
		{"duckdb comments do not nest", DuckDB, "SELECT /* /* */ 1; DROP TABLE t; /* */", []string{"SELECT /* /* */ 1", "DROP TABLE t"}},
		{"duckdb dollar quote", DuckDB, "SELECT $a$ ; $$ ; $a$; SELECT 2", []string{"SELECT $a$ ; $$ ; $a$", "SELECT 2"}},
		{"duckdb E string backslash", DuckDB, `SELECT E'a\';b'; SELECT 2`, []string{`SELECT E'a\';b'`, "SELECT 2"}},
		{"duckdb plain string has no backslash escape", DuckDB, `SELECT 'a\'; SELECT 2`, []string{`SELECT 'a\'`, "SELECT 2"}},
		{"duckdb backtick is not a quote", DuckDB, "SELECT `;`; SELECT 2", []string{"SELECT `", "`", "SELECT 2"}},
		{"unterminated string", Postgres, "SELECT 'oops; SELECT 2", []string{"SELECT 'oops; SELECT 2"}},
		{"empty", Postgres, " ; ;\n", nil},
		{"comment only", Postgres, "-- nothing", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, s := range c.d.Split(c.in) {
				got = append(got, c.in[s.Start:s.End])
			}
			if strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name     string
		d        Dialect
		in       string
		verb     string
		risk     tile.Risk
		readOnly bool
	}{
		{"select", Postgres, "select * from t", "SELECT", tile.RiskNone, true},
		{"show", MySQL, "SHOW TABLES", "SHOW", tile.RiskNone, true},
		{"describe", MySQL, "DESC t", "DESC", tile.RiskNone, true},
		{"explain", Postgres, "EXPLAIN SELECT 1", "EXPLAIN", tile.RiskNone, true},
		{"leading comment", Postgres, "/* x */ -- y\n SELECT 1", "SELECT", tile.RiskNone, true},
		{"leading paren", Postgres, "(SELECT 1)", "SELECT", tile.RiskNone, true},
		{"read-only cte", Postgres, "WITH a AS (SELECT 1) SELECT * FROM a", "WITH", tile.RiskNone, true},

		{"begin", Postgres, "BEGIN", "BEGIN", tile.RiskNone, true},
		{"start transaction", MySQL, "start transaction", "START", tile.RiskNone, true},
		{"commit", Postgres, "COMMIT WORK", "COMMIT", tile.RiskNone, true},
		{"rollback", MySQL, "ROLLBACK", "ROLLBACK", tile.RiskNone, true},
		{"begin read write is not plain control", Postgres, "BEGIN READ WRITE", "BEGIN", tile.RiskWrite, false},
		{"mariadb compound statement", MySQL, "BEGIN NOT ATOMIC DROP TABLE t; END", "BEGIN", tile.RiskWrite, false},
		{"start replica is a write", MySQL, "START REPLICA", "START", tile.RiskWrite, false},
		{"insert", Postgres, "INSERT INTO t VALUES (1)", "INSERT", tile.RiskWrite, false},
		{"update with where", Postgres, "UPDATE t SET a=1 WHERE id=2", "UPDATE", tile.RiskWrite, false},
		{"delete with where", MySQL, "DELETE FROM t WHERE id=2", "DELETE", tile.RiskWrite, false},
		{"unknown verb is not read-only", Postgres, "FROBNICATE t", "FROBNICATE", tile.RiskWrite, false},
		{"do block", Postgres, "DO $$ BEGIN DROP TABLE t; END $$", "DO", tile.RiskWrite, false},
		{"call", MySQL, "CALL p()", "CALL", tile.RiskWrite, false},
		{"select into creates a table", Postgres, "SELECT * INTO n FROM t", "SELECT", tile.RiskWrite, false},
		{"into outfile", MySQL, "SELECT * FROM t INTO OUTFILE '/x'", "SELECT", tile.RiskWrite, false},
		{"for update locks", Postgres, "SELECT * FROM t FOR UPDATE", "SELECT", tile.RiskWrite, false},
		{"grant", MySQL, "GRANT ALL ON *.* TO u", "GRANT", tile.RiskWrite, false},
		{"setval", Postgres, "SELECT setval('s', 5)", "SELECT", tile.RiskWrite, false},
		{"nextval in a subquery", Postgres, "SELECT * FROM (SELECT nextval('s')) x", "SELECT", tile.RiskWrite, false},
		{"schema-qualified setval", Postgres, "SELECT pg_catalog . setval('s', 5)", "SELECT", tile.RiskWrite, false},
		{"quoted setval", Postgres, `SELECT "setval"('s', 5)`, "SELECT", tile.RiskWrite, false},
		{"set_config lifts read-only", Postgres, "SELECT set_config('default_transaction_read_only', 'off', false)", "SELECT", tile.RiskWrite, false},
		{"set_config in a cte", Postgres, "WITH c AS (SELECT SET_CONFIG('a.b', 'x', false)) SELECT * FROM c", "WITH", tile.RiskWrite, false},
		{"terminate backend", Postgres, "SELECT pg_terminate_backend(42)", "SELECT", tile.RiskWrite, false},
		{"advisory lock", Postgres, "SELECT pg_advisory_lock(1)", "SELECT", tile.RiskWrite, false},
		{"large object export", Postgres, "SELECT lo_export(1, '/tmp/x')", "SELECT", tile.RiskWrite, false},
		{"dblink exec", Postgres, "SELECT dblink_exec('db', 'DELETE FROM t')", "SELECT", tile.RiskWrite, false},
		{"duckdb nextval", DuckDB, "SELECT nextval('s')", "SELECT", tile.RiskWrite, false},
		{"mariadb setval", MySQL, "SELECT SETVAL(s, 5)", "SELECT", tile.RiskWrite, false},
		{"mariadb backtick nextval", MySQL, "SELECT `nextval`(s)", "SELECT", tile.RiskWrite, false},
		{"mariadb next value for", MySQL, "SELECT NEXT VALUE FOR s", "SELECT", tile.RiskWrite, false},
		{"mysql get_lock", MySQL, "SELECT GET_LOCK('a', 1)", "SELECT", tile.RiskWrite, false},
		{"unicode-escaped set_config", Postgres, `SELECT U&"\0073et_config"('default_transaction_read_only', 'off', false)`, "SELECT", tile.RiskWrite, false},
		{"unicode-escaped name with uescape", Postgres, `SELECT u&"!0073et_config" UESCAPE '!'('a', 'b', false)`, "SELECT", tile.RiskWrite, false},
		{"unicode-escaped schema-qualified name", DuckDB, `SELECT pg_catalog.U&"\0073etval"('s', 5)`, "SELECT", tile.RiskWrite, false},
		{"u and a quoted name apart", Postgres, `SELECT u & "flags" FROM t`, "SELECT", tile.RiskNone, true},
		{"column named nextval", Postgres, "SELECT nextval, setval FROM t", "SELECT", tile.RiskNone, true},
		{"function name in a string", Postgres, "SELECT 'setval(1)'", "SELECT", tile.RiskNone, true},
		{"function name in a comment", Postgres, "SELECT 1 /* setval(1) */", "SELECT", tile.RiskNone, true},
		{"reading functions", Postgres, "SELECT currval('s'), lastval(), current_setting('a'), lo_get(1)", "SELECT", tile.RiskNone, true},
		{"explain does not call", Postgres, "EXPLAIN SELECT setval('s', 5)", "EXPLAIN", tile.RiskNone, true},
		{"explain analyze calls", Postgres, "EXPLAIN ANALYZE SELECT setval('s', 5)", "EXPLAIN", tile.RiskWrite, false},

		{"drop", Postgres, "drop table t", "DROP", tile.RiskDestructive, false},
		{"truncate", MySQL, "TRUNCATE t", "TRUNCATE", tile.RiskDestructive, false},
		{"delete no where", Postgres, "DELETE FROM t", "DELETE", tile.RiskDestructive, false},
		{"update no where", MySQL, "UPDATE t SET a=1", "UPDATE", tile.RiskDestructive, false},
		{"where only in subquery", Postgres, "DELETE FROM t USING (SELECT 1 FROM u WHERE x) s", "DELETE", tile.RiskDestructive, false},
		{"alter drop", Postgres, "ALTER TABLE t DROP COLUMN a", "ALTER", tile.RiskDestructive, false},
		{"alter add", Postgres, "ALTER TABLE t ADD COLUMN a int", "ALTER", tile.RiskWrite, false},

		{"explain analyze runs it", Postgres, "EXPLAIN ANALYZE DELETE FROM t", "EXPLAIN", tile.RiskDestructive, false},
		{"explain paren analyze", Postgres, "EXPLAIN (ANALYZE, BUFFERS) UPDATE t SET a=1 WHERE b=2", "EXPLAIN", tile.RiskWrite, false},
		{"writing cte", Postgres, "WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d", "WITH", tile.RiskDestructive, false},
		{"writing cte with where", Postgres, "WITH d AS (UPDATE t SET a=1 WHERE b=2 RETURNING *) SELECT * FROM d", "WITH", tile.RiskWrite, false},

		{"mysql executable comment", MySQL, "/*!50000 DROP TABLE t */", "DROP", tile.RiskDestructive, false},
		{"mysql executable comment no version", MySQL, "/*! DROP TABLE t */", "DROP", tile.RiskDestructive, false},
		{"mariadb executable comment", MySQL, "/*M!100100 TRUNCATE t */", "TRUNCATE", tile.RiskDestructive, false},
		{"mysql executable comment inside select", MySQL, "SELECT 1 /*! INTO OUTFILE '/x' */", "SELECT", tile.RiskWrite, false},
		{"pg treats that as a comment", Postgres, "SELECT 1 /*! DROP TABLE t */", "SELECT", tile.RiskNone, true},

		{"keyword in string is ignored", Postgres, "SELECT 'DROP TABLE t'", "SELECT", tile.RiskNone, true},
		{"keyword in identifier is ignored", Postgres, `SELECT "delete" FROM t`, "SELECT", tile.RiskNone, true},
		{"second statement counts", Postgres, "SELECT 1; DROP TABLE t", "DROP", tile.RiskDestructive, false},

		{"duckdb comment does not hide a drop", DuckDB, "SELECT /* /* */ 1; DROP TABLE t; /* */", "DROP", tile.RiskDestructive, false},
		{"duckdb copy to is a write", DuckDB, "COPY t TO 'out.csv'", "COPY", tile.RiskWrite, false},
		{"duckdb attach is a write", DuckDB, "ATTACH 'x.duckdb' AS x", "ATTACH", tile.RiskWrite, false},
		{"duckdb install is a write", DuckDB, "INSTALL httpfs", "INSTALL", tile.RiskWrite, false},
		{"duckdb from-first is not known to be read-only", DuckDB, "FROM t", "FROM", tile.RiskWrite, false},
		{"duckdb summarize is not known to be read-only", DuckDB, "SUMMARIZE t", "SUMMARIZE", tile.RiskWrite, false},

		{"sqlite begin immediate", SQLite, "BEGIN IMMEDIATE TRANSACTION", "BEGIN", tile.RiskNone, true},
		{"sqlite pragma is a write", SQLite, "PRAGMA query_only = 0", "PRAGMA", tile.RiskWrite, false},
		{"sqlite pragma read is still a write", SQLite, "PRAGMA table_info(t)", "PRAGMA", tile.RiskWrite, false},
		{"sqlite attach is a write", SQLite, "ATTACH 'x.db' AS x", "ATTACH", tile.RiskWrite, false},
		{"sqlite vacuum into is a write", SQLite, "VACUUM INTO '/tmp/x.db'", "VACUUM", tile.RiskWrite, false},
		{"sqlite insert or replace", SQLite, "INSERT OR REPLACE INTO t VALUES (1)", "INSERT", tile.RiskWrite, false},
		{"sqlite keyword in brackets is ignored", SQLite, "SELECT [delete] FROM t", "SELECT", tile.RiskNone, true},
		{"sqlite trigger body counts", SQLite, "CREATE TRIGGER t AFTER INSERT ON a BEGIN DELETE FROM b; END", "CREATE", tile.RiskDestructive, false},
		{"sqlite explain query plan", SQLite, "EXPLAIN QUERY PLAN DELETE FROM t", "EXPLAIN", tile.RiskNone, true},

		// UPDATE and DELETE that name an action, a privilege, an event, or a lock are plain writes (#125).
		{"on conflict do update", Postgres, "INSERT INTO t VALUES (1) ON CONFLICT (id) DO UPDATE SET a = excluded.a", "INSERT", tile.RiskWrite, false},
		{"on conflict on constraint do update", Postgres, "INSERT INTO t VALUES (1) ON CONFLICT ON CONSTRAINT t_pk DO UPDATE SET a = 1", "INSERT", tile.RiskWrite, false},
		{"on conflict with target where", Postgres, "INSERT INTO t VALUES (1) ON CONFLICT (id) WHERE b DO UPDATE SET a = 1", "INSERT", tile.RiskWrite, false},
		{"sqlite upsert", SQLite, "INSERT INTO t VALUES (1) ON CONFLICT(id) DO UPDATE SET a = 1", "INSERT", tile.RiskWrite, false},
		{"duckdb upsert", DuckDB, "INSERT INTO t VALUES (1) ON CONFLICT DO UPDATE SET a = 1", "INSERT", tile.RiskWrite, false},
		{"on duplicate key update", MySQL, "INSERT INTO t VALUES (1) ON DUPLICATE KEY UPDATE a = 1", "INSERT", tile.RiskWrite, false},
		{"on delete cascade", Postgres, "CREATE TABLE c (p int REFERENCES p ON DELETE CASCADE ON UPDATE CASCADE)", "CREATE", tile.RiskWrite, false},
		{"alter add foreign key", MySQL, "ALTER TABLE c ADD FOREIGN KEY (p) REFERENCES p (id) ON DELETE SET NULL", "ALTER", tile.RiskWrite, false},
		{"grant update", Postgres, "GRANT UPDATE ON t TO r", "GRANT", tile.RiskWrite, false},
		{"grant column update and delete", MySQL, "GRANT SELECT, UPDATE (a), DELETE ON db.t TO u", "GRANT", tile.RiskWrite, false},
		{"revoke delete", Postgres, "REVOKE DELETE ON t FROM r", "REVOKE", tile.RiskWrite, false},
		{"default privileges", Postgres, "ALTER DEFAULT PRIVILEGES IN SCHEMA s GRANT UPDATE, DELETE ON TABLES TO r", "ALTER", tile.RiskWrite, false},
		{"trigger after update", Postgres, "CREATE TRIGGER g AFTER UPDATE ON t FOR EACH ROW EXECUTE FUNCTION f()", "CREATE", tile.RiskWrite, false},
		{"trigger events", Postgres, "CREATE OR REPLACE TRIGGER g BEFORE INSERT OR UPDATE OF a OR DELETE ON t FOR EACH ROW EXECUTE FUNCTION f()", "CREATE", tile.RiskWrite, false},
		{"trigger instead of delete", Postgres, "CREATE TRIGGER g INSTEAD OF DELETE ON v FOR EACH ROW EXECUTE FUNCTION f()", "CREATE", tile.RiskWrite, false},
		{"sqlite trigger after delete", SQLite, "CREATE TEMP TRIGGER g AFTER DELETE ON a BEGIN INSERT INTO log VALUES (old.id); END", "CREATE", tile.RiskWrite, false},
		{"mysql trigger before update", MySQL, "CREATE DEFINER=`u`@`h` TRIGGER g BEFORE UPDATE ON t FOR EACH ROW SET NEW.a = 1", "CREATE", tile.RiskWrite, false},
		{"rule event", Postgres, "CREATE RULE r AS ON DELETE TO t DO INSTEAD NOTHING", "CREATE", tile.RiskWrite, false},
		{"policy for delete", Postgres, "CREATE POLICY p ON t FOR DELETE USING (owner = current_user)", "CREATE", tile.RiskWrite, false},
		{"for no key update", Postgres, "SELECT * FROM t FOR NO KEY UPDATE", "SELECT", tile.RiskWrite, false},
		{"for update of", Postgres, "SELECT * FROM t FOR UPDATE OF t SKIP LOCKED", "SELECT", tile.RiskWrite, false},

		// None of that makes a real DELETE or UPDATE without WHERE pass (#125).
		{"trigger body update without where", MySQL, "CREATE TRIGGER g AFTER UPDATE ON t FOR EACH ROW UPDATE b SET a = 1", "CREATE", tile.RiskDestructive, false},
		{"trigger body delete without where", SQLite, "CREATE TRIGGER g AFTER DELETE ON a BEGIN DELETE FROM b; END", "CREATE", tile.RiskDestructive, false},
		{"pg trigger event then body", Postgres, "CREATE TRIGGER g AFTER DELETE ON a FOR EACH ROW DELETE FROM b", "CREATE", tile.RiskDestructive, false},
		{"rule body", Postgres, "CREATE RULE r AS ON UPDATE TO t DO UPDATE u SET a = 1", "CREATE", tile.RiskDestructive, false},
		{"rule body after instead", Postgres, "CREATE RULE r AS ON DELETE TO t DO INSTEAD DELETE FROM u", "CREATE", tile.RiskDestructive, false},
		{"rule body insert on conflict then update", Postgres, "CREATE RULE r AS ON INSERT TO t DO (INSERT INTO u VALUES (1) ON CONFLICT DO NOTHING; UPDATE u SET a = 1)", "UPDATE", tile.RiskDestructive, false},
		{"upsert then update", Postgres, "INSERT INTO t VALUES (1) ON CONFLICT DO UPDATE SET a = 1; UPDATE t SET a = 2", "UPDATE", tile.RiskDestructive, false},
		{"upsert in a cte then delete", Postgres, "WITH i AS (INSERT INTO t VALUES (1) ON CONFLICT DO NOTHING RETURNING *) DELETE FROM t", "WITH", tile.RiskDestructive, false},
		{"event body", MySQL, "CREATE EVENT e ON SCHEDULE EVERY 1 DAY DO DELETE FROM t", "CREATE", tile.RiskDestructive, false},
		{"alter event named privileges", MySQL, "ALTER EVENT privileges DO DELETE FROM t", "ALTER", tile.RiskDestructive, false},
		{"lock clause then delete", Postgres, "WITH x AS (SELECT * FROM t FOR UPDATE) DELETE FROM t", "WITH", tile.RiskDestructive, false},
		{"duplicate key then update", MySQL, "INSERT INTO t VALUES (1) ON DUPLICATE KEY UPDATE a = 1; UPDATE t SET a = 2", "UPDATE", tile.RiskDestructive, false},
		{"grant then delete", Postgres, "GRANT DELETE ON t TO r; DELETE FROM t", "DELETE", tile.RiskDestructive, false},
		{"commented conflict", Postgres, "INSERT INTO t VALUES (1) /* ON CONFLICT */; DO UPDATE", "DO", tile.RiskDestructive, false},
		{"quoted keywords do not hide a delete", Postgres, `SELECT 'ON' "DUPLICATE"; DELETE FROM t`, "DELETE", tile.RiskDestructive, false},

		// A quoted EXPLAIN option is still ANALYZE (#125).
		{"explain quoted analyze", Postgres, `EXPLAIN ("analyze") DELETE FROM t`, "EXPLAIN", tile.RiskDestructive, false},
		{"explain quoted analyze true", Postgres, `EXPLAIN ("ANALYZE" true, buffers) UPDATE t SET a = 1 WHERE b = 2`, "EXPLAIN", tile.RiskWrite, false},
		{"explain quoted analyze calls", Postgres, `EXPLAIN ("Analyze") SELECT setval('s', 5)`, "EXPLAIN", tile.RiskWrite, false},
		{"explain unicode-escaped option", Postgres, `EXPLAIN (U&"\0061nalyze") DELETE FROM t`, "EXPLAIN", tile.RiskDestructive, false},
		{"explain quoted other option", Postgres, `EXPLAIN ("verbose") DELETE FROM t`, "EXPLAIN", tile.RiskNone, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.d.Classify(c.in)
			if got.Verb != c.verb || got.Risk != c.risk || got.ReadOnly != c.readOnly {
				t.Fatalf("got %+v, want verb=%s risk=%d readOnly=%v", got, c.verb, c.risk, c.readOnly)
			}
			if got.Risk != tile.RiskNone && got.Reason == "" {
				t.Fatal("a risky classification needs a reason")
			}
		})
	}
}

func TestRedact(t *testing.T) {
	cases := []struct {
		name string
		d    Dialect
		in   string
		want string
	}{
		{"pg role", Postgres, "CREATE ROLE a PASSWORD 'hunter2'", "CREATE ROLE a PASSWORD '***'"},
		{"pg encrypted", Postgres, "ALTER ROLE a ENCRYPTED PASSWORD 'hunter2' LOGIN", "ALTER ROLE a ENCRYPTED PASSWORD '***' LOGIN"},
		{"mysql identified by", MySQL, "CREATE USER a IDENTIFIED BY 'hunter2'", "CREATE USER a IDENTIFIED BY '***'"},
		{"mysql identified with", MySQL, "ALTER USER a IDENTIFIED WITH caching_sha2_password BY 'hunter2'", "ALTER USER a IDENTIFIED WITH caching_sha2_password BY '***'"},
		{"mysql set password", MySQL, "SET PASSWORD = 'hunter2'", "SET PASSWORD = '***'"},
		{"mysql password function", MySQL, "SET PASSWORD FOR a = PASSWORD('hunter2')", "SET PASSWORD FOR a = PASSWORD('***')"},
		{"pg server option", Postgres, "CREATE USER MAPPING FOR a SERVER s OPTIONS (password 'hunter2')", "CREATE USER MAPPING FOR a SERVER s OPTIONS (password '***')"},
		{"quote in password", Postgres, "CREATE ROLE a PASSWORD 'hun''ter2'", "CREATE ROLE a PASSWORD '***'"},
		{"order by string is untouched", Postgres, "SELECT 'x' FROM t ORDER BY 'y'", "SELECT 'x' FROM t ORDER BY 'y'"},
		{"column named password untouched", Postgres, "SELECT password FROM t WHERE a = 'keep'", "SELECT password FROM t WHERE a = 'keep'"},
		{"ordinary statement unchanged", Postgres, "SELECT 'hunter2'", "SELECT 'hunter2'"},
		{"mysql set password for", MySQL, "SET PASSWORD FOR 'a'@'%' = 'hunter2'", "SET PASSWORD FOR 'a'@'%' = '***'"},
		{"mysql set password for plain user", MySQL, "SET PASSWORD FOR a = 'hunter2'", "SET PASSWORD FOR a = '***'"},
		{"mysql replace old password", MySQL, "ALTER USER a IDENTIFIED BY 'new1' REPLACE 'old1'", "ALTER USER a IDENTIFIED BY '***' REPLACE '***'"},
		{"mysql current password", MySQL, "SET PASSWORD = 'new1' REPLACE 'old1'", "SET PASSWORD = '***' REPLACE '***'"},
		{"mysql replace statement untouched", MySQL, "REPLACE INTO t VALUES ('keep')", "REPLACE INTO t VALUES ('keep')"},
		{"mysql replication source", MySQL, "CHANGE REPLICATION SOURCE TO SOURCE_HOST='h', SOURCE_PASSWORD='hunter2'", "CHANGE REPLICATION SOURCE TO SOURCE_HOST='h', SOURCE_PASSWORD='***'"},
		{"mysql replication master", MySQL, "CHANGE MASTER TO MASTER_PASSWORD = 'hunter2'", "CHANGE MASTER TO MASTER_PASSWORD = '***'"},
		{"mysql start replica", MySQL, "START REPLICA USER='u' PASSWORD='hunter2'", "START REPLICA USER='u' PASSWORD='***'"},
		{"mysql double-quoted password", MySQL, `CREATE USER a IDENTIFIED BY "hunter2"`, `CREATE USER a IDENTIFIED BY '***'`},
		{"pg subscription connection", Postgres, "CREATE SUBSCRIPTION s CONNECTION 'host=h password=hunter2 dbname=d' PUBLICATION p", "CREATE SUBSCRIPTION s CONNECTION '***' PUBLICATION p"},
		{"pg subscription quoted password", Postgres, "ALTER SUBSCRIPTION s CONNECTION 'host=h password=''hun ter2'''", "ALTER SUBSCRIPTION s CONNECTION '***'"},
		{"pg dblink_connect", Postgres, "SELECT dblink_connect('c', 'host=h password=hunter2')", "SELECT dblink_connect('c', '***')"},
		{"pg dblink", Postgres, "SELECT * FROM dblink('host=h password=hunter2', 'SELECT 1') AS t(a int)", "SELECT * FROM dblink('***', 'SELECT 1') AS t(a int)"},
		{"pg dblink_exec", Postgres, "SELECT dblink_exec('dbname=d password=hunter2', 'DELETE FROM t')", "SELECT dblink_exec('***', 'DELETE FROM t')"},
		{"pg uri", Postgres, "SELECT dblink_connect('postgresql://u:hunter2@h/d')", "SELECT dblink_connect('***')"},
		{"pg escape string", Postgres, `SELECT dblink_connect(E'password=hunter2')`, `SELECT dblink_connect('***')`},
		{"pg dollar string", Postgres, "SELECT dblink_connect($$password=hunter2$$)", "SELECT dblink_connect('***')"},
		{"pg unicode string password", Postgres, "ALTER ROLE bob PASSWORD U&'secret'", "ALTER ROLE bob PASSWORD '***'"},
		{"pg lowercase unicode string password", Postgres, "ALTER ROLE bob PASSWORD u&'secret'", "ALTER ROLE bob PASSWORD '***'"},
		{"pg unicode string with escapes", Postgres, `CREATE ROLE bob PASSWORD U&'s\0065cr''et' LOGIN`, "CREATE ROLE bob PASSWORD '***' LOGIN"},
		{"pg unicode string with uescape", Postgres, "ALTER ROLE bob PASSWORD U&'s!0065cret' UESCAPE '!'", "ALTER ROLE bob PASSWORD '***' UESCAPE '!'"},
		{"pg unicode connection string", Postgres, "SELECT dblink_connect(U&'password=hunter2')", "SELECT dblink_connect('***')"},
		{"pg unicode string in subscription", Postgres, "CREATE SUBSCRIPTION s CONNECTION U&'host=h password=hunter2' PUBLICATION p", "CREATE SUBSCRIPTION s CONNECTION '***' PUBLICATION p"},
		{"duckdb unicode string password", DuckDB, "ATTACH U&'host=h password=hunter2' AS pg (TYPE postgres)", "ATTACH '***' AS pg (TYPE postgres)"},
		{"duckdb attach postgres", DuckDB, "ATTACH 'host=h password=hunter2' AS pg (TYPE postgres)", "ATTACH '***' AS pg (TYPE postgres)"},
		{"duckdb attach mysql", DuckDB, "ATTACH 'mysql:host=h user=u password=hunter2' AS m", "ATTACH '***' AS m"},
		{"duckdb create secret", DuckDB, "CREATE SECRET s (TYPE s3, KEY_ID 'AKIA1', SECRET 'hunter2', REGION 'eu')", "CREATE SECRET s (TYPE s3, KEY_ID '***', SECRET '***', REGION '***')"},
		{"duckdb create persistent secret", DuckDB, "CREATE OR REPLACE PERSISTENT SECRET (TYPE huggingface, TOKEN 'hunter2')", "CREATE OR REPLACE PERSISTENT SECRET (TYPE huggingface, TOKEN '***')"},
		{"duckdb azure connection string", DuckDB, "CREATE TEMPORARY SECRET (TYPE azure, CONNECTION_STRING 'AccountName=a;AccountKey=hunter2')", "CREATE TEMPORARY SECRET (TYPE azure, CONNECTION_STRING '***')"},
		{"state ends with the statement", MySQL, "SET PASSWORD FOR a = 'x'; SELECT 'keep' = 'keep'", "SET PASSWORD FOR a = '***'; SELECT 'keep' = 'keep'"},
		{"create secret ends with the statement", DuckDB, "CREATE SECRET (TYPE s3, SECRET 'x'); SELECT 'keep'", "CREATE SECRET (TYPE s3, SECRET '***'); SELECT 'keep'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.d.Redact(c.in); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// A U&'...' string is one token in PostgreSQL and DuckDB, and only when U& touches the quote.
func TestLexUnicodeString(t *testing.T) {
	kinds := func(d Dialect, s string) []tokenKind {
		var ks []tokenKind
		for _, tok := range d.lex(s) {
			ks = append(ks, tok.kind)
		}
		return ks
	}
	cases := []struct {
		d    Dialect
		in   string
		want []tokenKind
	}{
		{Postgres, "U&'a'", []tokenKind{tokString}},
		{Postgres, "u&'a''b'", []tokenKind{tokString}},
		{DuckDB, "U&'a'", []tokenKind{tokString}},
		{Postgres, "u & 'a'", []tokenKind{tokWord, tokOther, tokString}},
		{Postgres, "u&('a')", []tokenKind{tokWord, tokOther, tokOther, tokString, tokOther}},
		{Postgres, "menu&'a'", []tokenKind{tokWord, tokOther, tokString}},
		{Postgres, `U&"a"`, []tokenKind{tokWord, tokOther, tokIdent}},
		{MySQL, "u&'a'", []tokenKind{tokWord, tokOther, tokString}},
		{SQLite, "u&'a'", []tokenKind{tokWord, tokOther, tokString}},
	}
	for _, c := range cases {
		if got := kinds(c.d, c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s %q: got %v, want %v", c.d.id, c.in, got, c.want)
		}
	}
}

func FuzzDialects(f *testing.F) {
	for _, s := range []string{
		"SELECT 1; DROP TABLE t", "/*! DROP */", "$a$ $$ $a$", "E'\\''", "U&'", "u&'a''", "'", "\"", "`", "/*", "--", "#",
		"$", "$$", "$a", "/*M!", "WITH (", ")))", "EXPLAIN (", "PASSWORD", "IDENTIFIED BY '", "\x00\xff",
		"DELIMITER $$\nSELECT 1; DROP TABLE t$$", "delimiter ;;\nEND;;\nDELIMITER ;\n", "DELIMITER '", "DELIMITER \\",
		"SELECT 1; DELIMITER //\n", "\tDELIMITER\r\n",
		"SET PASSWORD FOR a = '", "CREATE SECRET (", "'password=", "SOURCE_PASSWORD=", "ALTER USER a IDENTIFIED BY 'x' REPLACE", "[", "[a;b]", "CREATE TRIGGER t BEGIN SELECT 1; END;", "CREATE TEMP TRIGGER t BEGIN SELECT CASE WHEN 1 THEN 2 END; END; DROP TABLE t",
		"INSERT INTO t VALUES (1) ON CONFLICT (a) DO UPDATE SET b = 1", "ON DUPLICATE KEY UPDATE", "CREATE TRIGGER g AFTER UPDATE OR DELETE ON t FOR EACH ROW DELETE FROM u",
		"GRANT UPDATE ON t TO r", "SELECT 1 FOR NO KEY UPDATE", `EXPLAIN ("analyze") DELETE FROM t`, `EXPLAIN (U&"\0061nalyze") DELETE FROM t`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		for _, d := range []Dialect{Postgres, MySQL, SQLite, DuckDB} {
			last := 0
			c := d.Classify(in)
			for _, s := range d.Split(in) {
				if s.Start < last || s.End <= s.Start || s.End > len(in) {
					t.Fatalf("bad span %+v after %d for %q", s, last, in)
				}
				last = s.End
				// The whole text never reads as safer than a statement in it.
				if sc := d.Classify(in[s.Start:s.End]); sc.Risk > c.Risk || (c.ReadOnly && !sc.ReadOnly) {
					t.Fatalf("statement %q is %+v but the text is %+v", in[s.Start:s.End], sc, c)
				}
			}
			if c.ReadOnly && c.Risk != tile.RiskNone {
				t.Fatalf("read-only and risky: %+v for %q", c, in)
			}
			r := d.Redact(in)
			// No literal left behind holds a password, and a second pass changes nothing.
			for _, tok := range d.lex(r) {
				if tok.kind == tokString && redact.Has(r[tok.start:tok.end]) {
					t.Fatalf("literal %q kept in %q from %q", r[tok.start:tok.end], r, in)
				}
			}
			if again := d.Redact(r); again != r {
				t.Fatalf("redacting %q again gave %q", r, again)
			}
		}
	})
}

func TestClassifyEffects(t *testing.T) {
	cases := []struct {
		d      Dialect
		in     string
		tx     tile.TxEffect
		schema bool
	}{
		{Postgres, "BEGIN", tile.TxBegin, false},
		{MySQL, "START TRANSACTION", tile.TxBegin, false},
		{Postgres, "COMMIT", tile.TxEnd, false},
		{MySQL, "rollback work", tile.TxEnd, false},
		{Postgres, "END", tile.TxEnd, false},
		{MySQL, "COMMIT AND CHAIN", tile.TxBegin, false},
		{MySQL, "COMMIT AND NO CHAIN", tile.TxEnd, false},
		{Postgres, "ROLLBACK TO s", tile.TxNone, false},
		{MySQL, "BEGIN NOT ATOMIC SELECT 1; END", tile.TxNone, false},
		{Postgres, "SELECT 1", tile.TxNone, false},
		{Postgres, "CREATE TABLE t (a int)", tile.TxNone, true},
		{MySQL, "ALTER TABLE t ADD b int", tile.TxNone, true},
		{Postgres, "DROP VIEW v", tile.TxNone, true},
		{MySQL, "RENAME TABLE a TO b", tile.TxNone, true},
		{MySQL, "TRUNCATE t", tile.TxNone, true},
		{Postgres, "INSERT INTO t VALUES (1)", tile.TxNone, false},
		{Postgres, "SELECT 1; CREATE INDEX i ON t (a)", tile.TxNone, true},
		{SQLite, "BEGIN EXCLUSIVE", tile.TxBegin, false},
		{Postgres, "BEGIN ISOLATION LEVEL SERIALIZABLE", tile.TxBegin, false},
		{Postgres, "begin work isolation level repeatable read, read only, not deferrable", tile.TxBegin, false},
		{Postgres, "START TRANSACTION READ WRITE", tile.TxBegin, false},
		{MySQL, "START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY", tile.TxBegin, false},
		{DuckDB, "BEGIN TRANSACTION READ ONLY", tile.TxBegin, false},
		{Postgres, "ABORT", tile.TxEnd, false},
		{Postgres, "ABORT TRANSACTION AND CHAIN", tile.TxBegin, false},
		{MySQL, "BEGIN NOT ATOMIC DELETE FROM t; END", tile.TxNone, false},
		{Postgres, "BEGIN READ ONLY DELETE FROM t", tile.TxNone, false},
		{Postgres, "COMMIT READ ONLY", tile.TxNone, false},
		{SQLite, "END TRANSACTION", tile.TxEnd, false},
		{SQLite, "CREATE TRIGGER t AFTER INSERT ON a BEGIN SELECT 1; END", tile.TxNone, true},
	}
	for _, c := range cases {
		got := c.d.Classify(c.in)
		if got.Tx != c.tx || got.Schema != c.schema {
			t.Errorf("%q: tx %v schema %v, want tx %v schema %v", c.in, got.Tx, got.Schema, c.tx, c.schema)
		}
	}
}

// TestClassifyTxAccess checks that a read-only profile allows transactions, except one that asks
// the server to lift the session's own read-only mode.
func TestClassifyTxAccess(t *testing.T) {
	for in, readOnly := range map[string]bool{
		"BEGIN READ ONLY": true,
		"START TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ ONLY": true,
		"BEGIN ISOLATION LEVEL READ UNCOMMITTED":                    true,
		"ABORT":                                                     true,
		"BEGIN READ WRITE":                                          false,
		"START TRANSACTION READ ONLY, READ WRITE":                   false,
		"BEGIN READ":                                                false,
		"BEGIN NOT ATOMIC DELETE FROM t":                            false,
		"BEGIN READ ONLY DELETE FROM t":                             false,
		"ABORT DELETE FROM t":                                       false,
		"START TRANSACTION, DELETE FROM t":                          false,
	} {
		if got := Postgres.Classify(in); got.ReadOnly != readOnly {
			t.Errorf("%q: %+v, want read-only %v", in, got, readOnly)
		}
	}
}
