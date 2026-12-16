{ config, ... }:
let
  mkVlanHost = config.lib.foxDenSys.mkVlanHost;
in
{
  foxDen.services.homeassistant = config.lib.foxDen.sops.mkIfAvailable {
    enable = true;
    host = "homeassistant";
    tls.enable = true;
    zwaveSerialPort = "/dev/serial/by-id/usb-Silicon_Labs_CP2102N_USB_to_UART_Bridge_Controller_6c1834604b45eb11913ea552b003b68c-if00-port0";
    # The SNDWAY SW-525B sound level meter (sndway_spl, pyusb)
    devices = [ "char-usb_device" ];
    mqttUsers = [
      "homeassistant"
      "doorbell"
    ];
  };

  # The USB sticks ZHA (Sonoff, ttyACM) and cc1101duino (FTDI, ttyUSB) open
  # through /dev/serial/by-id, and Z-Wave JS UI's (CP2102N) are dialout's
  # already. pyusb opens the SNDWAY meter's raw USB device.
  services.udev.extraRules = ''
    SUBSYSTEM=="usb", ATTR{idVendor}=="0483", ATTR{idProduct}=="5750", GROUP="hass", MODE="0660"
  '';

  foxDen.hosts.hosts.homeassistant = mkVlanHost 3 {
    dns = {
      fqdns = [ "homeassistant.foxden.network" ];
      dynDns = true;
    };
    webservice.enable = true;
    # The VM's, which the devices on iot have in their ARP caches. Static
    # addresses, outside the DHCP pool, so no reservation any more
    mac = "52:54:00:e9:7e:50";
    addresses = [
      "10.3.10.1/16"
      # Without an AAAA the gateway forwards AAAA queries to public DNS, whose
      # CNAME to wan then makes clients resolve the WAN address for A, too
      "fd2c:f4cb:63be:3::a01/64"
    ];
    # command_line's pings (PC power state) without CAP_NET_RAW
    sysctls."net.ipv4.ping_group_range" = "0 2147483647";
  };
}
