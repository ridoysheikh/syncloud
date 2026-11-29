#!/bin/sh
# Builds a copy of a database from the recovery storage and keeps it current
# (Phase 29e): the latest base backup, then PostgreSQL in standby mode,
# replaying the archive. It reads the storage and writes nothing to it.
# Progress lines:
#   copied <KiB>     while the base backup is fetched
#   replayed <lsn>   while the archive is replayed
# TERM stops it cleanly (exit 0): the data directory is then a replica's, and
# the database's own server promotes it.
set -u
umask 077
data=/data/pgdata
. /usr/local/bin/walg-restore-env
mkdir -p "$data" /data/run && chmod 0700 "$data" /data/run || exit 1
(while sleep 10; do echo "copied $(du -sk "$data" 2>/dev/null | cut -f1)"; done) &
sizes=$!
wal-g backup-fetch "$data" LATEST || { echo "the base backup could not be fetched" >&2; exit 1; }
kill "$sizes" 2>/dev/null

rm -f "$data/recovery.signal"
touch "$data/standby.signal"
options="-k /tmp -c listen_addresses='' -c archive_mode=off -c hot_standby=on -c primary_conninfo=''"
options="$options -c restore_command='/usr/local/bin/walg-restore-wal %f %p' -c recovery_target_timeline=latest -c wal_retrieve_retry_interval=2s"
# A standby needs these at least as high as the primary had them.
for pair in max_connections:max_connections max_worker_processes:max_worker_processes max_wal_senders:max_wal_senders \
  max_prepared_xacts:max_prepared_transactions max_locks_per_xact:max_locks_per_transaction; do
  value=$(pg_controldata -D "$data" | sed -n "s/^${pair%:*} setting: *//p")
  [ -z "$value" ] || options="$options -c ${pair#*:}=$value"
done

stop() {
  pg_ctl -D "$data" -w -t 600 -m fast stop
  exit $?
}
trap stop TERM INT
pg_ctl -D "$data" -w -t 2147483 -o "$options" start || { echo "PostgreSQL did not start on the copy" >&2; exit 1; }
while pg_ctl -D "$data" status >/dev/null; do
  lsn=$(psql -h /tmp -U syncloud_admin -d postgres -qAtc 'SELECT pg_last_wal_replay_lsn()' 2>/dev/null)
  [ -z "$lsn" ] || echo "replayed $lsn"
  sleep 2 &
  wait $!
done
echo "PostgreSQL stopped: the copy failed" >&2
exit 1
