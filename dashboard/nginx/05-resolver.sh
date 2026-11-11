#!/bin/sh
# Point nginx's resolver at whatever DNS server the container uses (Docker's
# embedded DNS in Compose, kube-dns in Kubernetes).
ns=$(awk '/^nameserver/ { print $2; exit }' /etc/resolv.conf)
echo "resolver ${ns} valid=5s ipv6=off;" > /etc/nginx/conf.d/00-resolver.conf
