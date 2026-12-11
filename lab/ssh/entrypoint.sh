#!/bin/sh
set -eu
ssh-keygen -A
cp /run/lab-authorized-key /home/lab/.ssh/authorized_keys
chown lab:lab /home/lab/.ssh/authorized_keys
chmod 600 /home/lab/.ssh/authorized_keys
su-exec lab /usr/local/bin/lab-service start
exec /usr/sbin/sshd -D -e
