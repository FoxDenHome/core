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

  islandfox = host: {
    inherit host;
    system = "islandfox";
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
    # The home hubs (Apple TVs, HomePods) open HomeKit sessions to the bridge
    # and send the camera streams' RTCP back to it, on ports it picks
    ++ (map
      (net: {
        source = net;
        destination = islandfox "homebridge";
        comment = "iot-homebridge";
      })
      [
        iotNets.ipv4
        iotNets.ipv6
      ]
    )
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
