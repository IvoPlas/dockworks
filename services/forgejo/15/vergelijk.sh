#!/bin/sh
# Na sqlite-naar-mysql.py: per tabel aantal rijen en som van id in SQLite en MySQL; verschillen eerst.
#
#   usage: vergelijk.sh <gitea.db> <mysql-database>
#   uit:   tabel  sqlite-rijen  mysql-rijen  sqlite-som-id  mysql-som-id  [VERSCHIL]
set -eu
DB=$1
MY=$2
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

docker exec dockworks_mysql_8 sh -c "mysql -uroot -p\"\$MYSQL_ROOT_PASSWORD\" -N -B -e \"select table_name from information_schema.tables where table_schema='$MY'\" 2>/dev/null" > "$TMP/tabellen"

# Eén query per kant: COUNT(*) en SUM(id) per tabel (id als die kolom bestaat, anders 0)
: > "$TMP/my.sql"
while read -r t; do
  heeft_id=$(sqlite3 "file:$DB?immutable=1" "select count(*) from pragma_table_info('$t') where name='id'" 2>/dev/null || echo 0)
  som=$([ "$heeft_id" = 1 ] && echo 'coalesce(sum(`id`),0)' || echo 0)
  echo "select '$t', count(*), $som from \`$t\`;" >> "$TMP/my.sql"
  if sqlite3 "file:$DB?immutable=1" "select 1 from sqlite_master where type='table' and name='$t'" | grep -q 1; then
    sqlite3 -separator '	' "file:$DB?immutable=1" "select '$t', count(*), $(echo "$som" | tr -d '`') from \`$t\`;"
  else
    printf '%s\t-\t-\n' "$t"
  fi
done < "$TMP/tabellen" | sort > "$TMP/sqlite"
docker exec -i dockworks_mysql_8 sh -c "mysql -uroot -p\"\$MYSQL_ROOT_PASSWORD\" -N -B $MY 2>/dev/null" < "$TMP/my.sql" | sort > "$TMP/mysql"

join -t '	' "$TMP/sqlite" "$TMP/mysql" | awk -F'\t' '{v = ($2 != $4 || $3 != $5) ? "VERSCHIL" : ""; printf "%s\t%s\t%s\t%s\t%s\t%s\n", $1, $2, $4, $3, $5, v}' \
  | sort -t '	' -k6,6r -k1,1
