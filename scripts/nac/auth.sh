#!/bin/sh
set -eu
addr="10.1.60.1$1"
ip addr replace "$addr/24" dev eth0
for i in 1 3; do
cat >/tmp/eth$i.conf <<END
interface=eth$i
driver=wired
ctrl_interface=/run/hostapd
ieee8021x=1
eapol_version=1
use_pae_group_addr=1
own_ip_addr=$addr
nas_identifier=Employee-$1-$i
auth_server_addr=10.1.60.2
auth_server_port=1812
auth_server_shared_secret=Huawei@123
acct_server_addr=10.1.60.2
acct_server_port=1813
acct_server_shared_secret=Huawei@123
END
done
exec hostapd -dd /tmp/eth1.conf /tmp/eth3.conf
