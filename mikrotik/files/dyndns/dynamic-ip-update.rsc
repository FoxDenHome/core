:local ipaddrfind [ /ip/address/find interface=wan ]
:if ([:len $ipaddrfind] < 1) do={
    :log warning "No WAN IPv4 address found"
    :exit
}
:local ipaddrcidr [/ip/address/get ($ipaddrfind->0) address]
:local ipaddr ([:deserialize value=$ipaddrcidr from=dsv delimiter="/" options=dsv.plain]->0->0)

/ip/firewall/nat/set [ find comment="Hairpin" dst-address!=$ipaddr ] dst-address=$ipaddr

:local isprimary 0
#[ /interface/vrrp/get vrrp-mgmt-gateway master ]
:if ([/system/identity/get name] = "router") do={
    :set isprimary 1
}

# Sets the A record of $host through its ClouDNS dynamic URL key, unless
# ClouDNS already serves $ipaddr
:local dyndnsUpdate do={
    :local logputerror do={
        :log error $1
        :put $1
    }

    :local ns "pns41.cloudns.net"
    :delay 1s
    :put ("[DynDNS] Beginning update of $host at $ns to $ipaddr")
    :do {
        :local srvip [:resolve $ns type=ipv4]
        :local dnsip [:resolve $host type=ipv4 server=$srvip]
        if ($dnsip=$ipaddr) do={
            :put ("[DynDNS] IP address already up to date for $host at $ns")
            :return ""
        }
    } on-error={
        $logputerror ("[DynDNS] Unable to resolve current IP for $host at $ns")
        :return ""
    }

    :delay 5s

    :do {
        :local result [/tool/fetch mode=https url=("https://ipv4.cloudns.net/api/dynamicURL/?q=" . $key . "&ip=" . $ipaddr) as-value output=user]
        :put ("[DynDNS] Result of $host at $ns to $ipaddr: " . ($result->"data"))
    } on-error={
        $logputerror ("[DynDNS] Unable to update $host at $ns to $ipaddr")
    }
}

# SPECIAL HOSTS #

if ($isprimary) do={
    # HOSTS #
}
