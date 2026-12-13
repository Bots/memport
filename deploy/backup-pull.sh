#!/bin/sh
# Forced command for the off-server backup key, in ~deploy/memport/ on
# the server. authorized_keys runs this whatever the client asks for,
# so that key can fetch the newest snapshot and do nothing else:
#
#   command="/home/deploy/memport/backup-pull.sh",restrict ssh-ed25519 AAAA... memport-backup@pi
#
# stdout is a tar of the newest folder in the memport_backups volume.
exec docker exec memport /memport-web admin backup-latest --out /backup
