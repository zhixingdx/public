#!/bin/sh
set -eu
export SQL_PASSWORD="$MYSQL_PWD"
for schema in temporal visibility; do
  db=temporal
  [ "$schema" = temporal ] || db=temporal_visibility
  tool() { temporal-sql-tool --plugin mysql8 --ep mysql -p 3306 -u temporal --db "$db" "$@"; }
  tool setup-schema -v 0.0
  tool update-schema -d "/etc/temporal/schema/mysql/v8/$schema/versioned"
done
