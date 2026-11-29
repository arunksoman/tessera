# Reads benchstat CSV and prints each regression over `limit` percent as
# REGRESSION<tab>metric<tab>benchmark<tab>change. Exits 1 if there is one, 2 on unreadable input.
# Columns: name, base, base CI, head, head CI, change, p-value. "~" means no significant change.
# Only units where more is worse count: rows/s and other rates are skipped.
BEGIN { FS = ","; OFS = "\t" }
/^pkg: / { pkg = substr($0, 6); sub(/\r$/, "", pkg) }
$2 == "sec/op" || $2 == "B/op" || $2 == "allocs/op" { unit = $2; tables++; next }
$1 == "" { unit = "" }
$1 == "geomean" || unit == "" { next }
$6 ~ /^\+[0-9.]+%$/ {
	change = $6
	gsub(/[+%]/, "", change)
	if (change + 0 > limit + 0) {
		print "REGRESSION", unit, pkg "." $1, $6
		bad = 1
	}
}
# From zero, benchstat gives no percentage: any growth is a regression.
$6 == "+Inf%" || $6 == "?" && $2 == "0" && $4 + 0 > 0 { print "REGRESSION", unit, pkg "." $1, "from 0 to " $4; bad = 1 }
END { if (!tables) exit 2; exit bad }
