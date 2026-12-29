set -eu
cd /etc/raddb
cat >mods-enabled/eap <<'END'
eap {
 default_eap_type = md5
 md5 {
 }
}
END
: > users
for user in market procure finance hr; do
 cat >> users <<END
$user Cleartext-Password := "Huawei@123"
    Tunnel-Type = VLAN,
    Tunnel-Medium-Type = IEEE-802,
    Tunnel-Private-Group-Id = "$user"

END
done
for pair in "$@"; do
 mac=${pair%:*}
 cat >> users <<END
$mac Cleartext-Password := "$mac"
    Tunnel-Type = VLAN,
    Tunnel-Medium-Type = IEEE-802,
    Tunnel-Private-Group-Id = "${pair#*:}"

END
done
for ip in 10.1.60.1 10.1.60.3 10.1.60.11 10.1.60.12; do
 cat >>clients.conf <<END
client $ip {
 ipaddr = $ip
 secret = Huawei@123
}
END
done
exec radiusd -X
