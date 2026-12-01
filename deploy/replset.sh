#!/bin/bash
# Runs a 3-member replica set inside one container: members are
# localhost:27017 (primary, priority 2), localhost:27117 and localhost:27217.
# One container keeps the member host names valid both inside the container
# and from the host, so drivers outside can discover and reach every member.
set -euo pipefail
for port in 27017 27117 27217; do
  mkdir -p "/data/db/$port"
  log=/var/log/mongodb/mongod.log
  [ "$port" != 27017 ] && log="/var/log/mongodb/mongod-$port.log"
  mongod --replSet=rs0 --bind_ip_all --port="$port" --dbpath="/data/db/$port" \
    --profile=1 --slowms=0 --logpath="$log" \
    --wiredTigerCacheSizeGB=0.25 & # default is ~50% of RAM each: 3 would overcommit
done
wait -n # exit, and fail the container, if any mongod exits
