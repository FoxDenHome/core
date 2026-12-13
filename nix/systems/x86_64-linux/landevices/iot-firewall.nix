{ lib, foxDenLib, ... }:
let
  baseRule = {
    table = "filter";
    chain = "forward";
    action = "accept";
  };

  iotNets = {
    ipv4 = "10.3.0.0/16";
    ipv6 = "fd2c:f4cb:63be:3::/64";
  };

  lanNets = {
    ipv4 = "10.2.0.0/16";
    ipv6 = "fd2c:f4cb:63be:2::/64";
  };

  islandfox = host: {
    inherit host;
    system = "islandfox";
  };

  landevices = host: {
    inherit host;
    system = "landevices";
  };

  # HomeAssistant (iot) reaching what it drives on lan
  fromHomeAssistant = destination: protocol: dstport: comment: {
    source = islandfox "homeassistant";
    inherit
      destination
      protocol
      dstport
      comment
      ;
  };

  # HomeBridge (iot) reaching what it bridges, and its clients on lan
  fromHomeBridge = destination: protocol: dstport: comment: {
    source = islandfox "homebridge";
    inherit
      destination
      protocol
      dstport
      comment
      ;
  };
in
{
  # The iot VLAN (3) holds devices running firmware we don't control. lan and
  # mgmt reach into it (apps, AirPlay, HomeKit, printing, monitoring), it only
  # answers them, apart from the openings below. mDNS is reflected between
  # lan and iot by the gateway (routers.nix, mdns).
  foxDen.firewall.rules = map (rule: baseRule // rule) (
    (map (
      rule:
      rule
      // {
        destination = if foxDenLib.util.isIPv4 rule.source then iotNets.ipv4 else iotNets.ipv6;
      }
    ) (foxDenLib.firewall.templates.trusted "iot"))
    # HomeBridge (iot) bridges UniFi Protect: the NVR's API and event
    # websocket, and the cameras' RTSPS streams
    ++ (map (port: fromHomeBridge (landevices "nvr") "tcp" port "homebridge-nvr-${toString port}") [
      443
      7441
    ])
    # and sends camera streams (SRTP) to iPhones on lan, to the ports the
    # controller picks when it sets one up
    ++ (map (net: fromHomeBridge net "udp" null "homebridge-lan-srtp") [
      lanNets.ipv4
      lanNets.ipv6
    ])
    # Its PC power switches (configuration.yaml), voice pipeline (wyoming)
    # and conversation agent
    ++ (lib.flatten (
      map (pc: fromHomeAssistant { host = pc; } "tcp" 6666 "homeassistant-shutdownd-${pc}") [
        "fennec"
        "wizzy-desktop"
      ]
    ))
    ++ [
      (fromHomeAssistant (islandfox "voice") "tcp" 10200 "homeassistant-voice-tts")
      (fromHomeAssistant (islandfox "voice") "tcp" 10300 "homeassistant-voice-stt")
      (fromHomeAssistant (islandfox "llm") "tcp" 80 "homeassistant-llm")
    ]
  );
}
