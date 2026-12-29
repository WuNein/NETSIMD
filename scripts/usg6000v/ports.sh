    mac=$(cat /sys/class/net/eth0/address | tr ':' '-')
    echo "system_mac = $mac" > /hda1/ensp/resource.cfg
    i=0
    while [ "$i" -lt 8 ]; do
      ifconfig eth$i up
      echo "interface[$i] = socket[local:127.0.0.1:$((31001+i)) dest:127.0.0.1:$((32001+i)) role:server protocol:udp] [port_phy card_id:0 panel_port:$i port_name:GE0/0/$i cpu_port:0 encap_flag:0 engine_type:0 port_type:1 mod_id:0 port_id:$i phy_id:$i]" >> /hda1/ensp/resource.cfg
      i=$((i+1))
    done
    /bin/port-bridge 8 >/tmp/bridge.log 2>&1 &
    /bin/vrp
