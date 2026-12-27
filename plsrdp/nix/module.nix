{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.plsrdp;
  kde = pkgs.kdePackages;
  takeover = cfg.conflictPolicy == "takeover";
  loginctl = "${config.systemd.package}/bin/loginctl";
  systemctl = "${config.systemd.package}/bin/systemctl";

  # The display manager's PAM services whose account phase runs plsrdp-pam-hook.
  dmPamServices =
    lib.optional config.services.displayManager.sddm.enable "sddm"
    ++ lib.optional (config.services.displayManager.plasma-login-manager.enable or false) "plasmalogin";

  # Run by plsrdp-helper as the user inside the new logind session. Like a display
  # manager's session wrapper: load the login environment, then start Plasma.
  sessionCommand = pkgs.writeShellScript "plsrdp-session" ''
    if [ -z "''${__ETC_PROFILE_SOURCED:-}" ] && [ -f /etc/profile ]; then . /etc/profile; fi
    if [ -f "$HOME/.profile" ]; then . "$HOME/.profile"; fi
    exec ${kde.plasma-workspace}/libexec/plasma-dbus-run-session-if-needed \
      ${kde.plasma-workspace}/bin/startplasma-wayland
  '';

  # Replaces ExecStart of plasma-kwin_wayland.service (see docs/spikes/S1.md, S7.md).
  # What kind of session this is comes from logind, not the environment: the user manager
  # outlives a session, and still carries a remote session's PLSRDP_* variables when the
  # user next logs in at the machine.
  kwinLauncher = pkgs.writeShellScript "plsrdp-kwin-launch" ''
    # Units declared in NixOS get a minimal PATH, but kwin_wayland_wrapper spawns
    # "kwin_wayland" via PATH and fails silently without it. /run/wrappers/bin first
    # keeps KWin's cap_sys_nice wrapper.
    export PATH="/run/wrappers/bin:/run/current-system/sw/bin:$PATH"
    service= seat=
    sid=$(${loginctl} show-user "$(id -u)" -p Display --value 2>/dev/null) || sid=
    if [ -n "$sid" ]; then
      service=$(${loginctl} show-session "$sid" -p Service --value 2>/dev/null) || service=
      seat=$(${loginctl} show-session "$sid" -p Seat --value 2>/dev/null) || seat=
    elif [ -n "''${PLSRDP_SESSION:-}" ]; then
      service=plsrdp seat="''${PLSRDP_SEAT:+seat0}"
    fi
    if [ "$service" = plsrdp ] && [ -z "$seat" ]; then
      exec ${kde.kwin}/bin/kwin_wayland_wrapper --xwayland --virtual \
        --width "''${PLSRDP_WIDTH:-${toString cfg.defaultResolution.width}}" \
        --height "''${PLSRDP_HEIGHT:-${toString cfg.defaultResolution.height}}"
    fi
    if [ "$service" = plsrdp ]; then
      # A remote login's session on the seat starts on the monitors (KWin needs DRM
      # master once), so it is locked before its first client starts; plsrdp-guard then
      # takes the seat and the session is unlocked for the remote client.
      exec ${kde.kwin}/bin/kwin_wayland_wrapper --xwayland --lockscreen
    fi
    exec ${kde.kwin}/bin/kwin_wayland_wrapper --xwayland
  '';

  helperSocket = "/run/plsrdp-helper.sock";
  # Created by plsrdpd in its RuntimeDirectory; agents connect to it (see docs/security.md).
  agentSocket = "/run/plsrdp/agent.sock";

  # The page starts OAuth logins with it and plsrdp-helper redeems the code with it; the
  # provider must have it registered.
  oauthRedirectUri = "${cfg.oauth.publicUrl}/oauth/callback";
in
{
  options.services.plsrdp = {
    enable = lib.mkEnableOption "plsrdp, remote Plasma Wayland sessions over HTTPS";

    package = lib.mkOption {
      type = lib.types.package;
      description = "The plsrdp package.";
    };

    webPackage = lib.mkOption {
      type = lib.types.package;
      description = "Static web client served by plsrdpd (share/plsrdp/web).";
    };

    listenAddress = lib.mkOption {
      type = lib.types.str;
      default = "0.0.0.0";
      description = "Address the HTTPS server (and the native RDP listener) listens on.";
    };

    port = lib.mkOption {
      type = lib.types.port;
      default = 443;
      description = "Port the HTTPS server listens on.";
    };

    tls = {
      certFile = lib.mkOption {
        type = lib.types.nullOr lib.types.path;
        default = null;
        description = "PEM certificate chain. When null, a self-signed certificate is generated in /var/lib/plsrdp.";
      };
      keyFile = lib.mkOption {
        type = lib.types.nullOr lib.types.path;
        default = null;
        description = "PEM private key for {option}`services.plsrdp.tls.certFile`.";
      };
    };

    allowedUsers = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      example = [ "alice" ];
      description = ''
        Users allowed to log in. Empty allows every user that PAM accepts, except root;
        restricting this is recommended. root can only log in when listed here by name.
        Refused users are told their password was wrong.
      '';
    };

    oauth = {
      enable = lib.mkEnableOption ''
        logging in to the web page through an OAuth provider (OpenID Connect), besides
        passwords. The provider's `preferred_username` must be a user of this machine
        listed in {option}`services.plsrdp.allowedUsers`; everyone else is refused. The
        client at the provider must be a public one (no secret, PKCE with S256), with
        `<publicUrl>/oauth/callback` as its redirect URI
      '';
      name = lib.mkOption {
        type = lib.types.str;
        default = "OAuth";
        example = "Kanidm";
        description = "What the login button calls the provider.";
      };
      publicUrl = lib.mkOption {
        type = lib.types.strMatching "https://[^/]+";
        example = "https://desk.example.org";
        description = "Where browsers reach plsrdp, without a trailing slash.";
      };
      issuer = lib.mkOption {
        type = lib.types.str;
        example = "https://idm.example.org/oauth2/openid/plsrdp";
        description = "The provider's issuer, exactly as in its ID tokens.";
      };
      clientId = lib.mkOption {
        type = lib.types.str;
        default = "plsrdp";
        description = "The client's ID at the provider.";
      };
      authorizeUrl = lib.mkOption {
        type = lib.types.strMatching "https://.+";
        example = "https://idm.example.org/ui/oauth2";
        description = "The provider's authorization endpoint.";
      };
      tokenUrl = lib.mkOption {
        type = lib.types.strMatching "https://.+";
        example = "https://idm.example.org/oauth2/token";
        description = "The provider's token endpoint, which this machine must reach.";
      };
    };

    defaultResolution = {
      width = lib.mkOption {
        type = lib.types.ints.between 200 8192;
        default = 1920;
        description = "Session width when the browser does not report one.";
      };
      height = lib.mkOption {
        type = lib.types.ints.between 200 8192;
        default = 1080;
        description = "Session height when the browser does not report one.";
      };
    };

    conflictPolicy = lib.mkOption {
      type = lib.types.enum [
        "refuse"
        "takeover"
      ];
      default = "refuse";
      description = ''
        What to do when the user logs in remotely while they have a desktop on the
        machine itself. Plasma runs as units of the per-user systemd manager, so one user
        cannot run two Plasma sessions at once.

        `refuse` turns the remote login away. `takeover` takes that desktop off the
        monitors and continues it remotely: plsrdp-guard holds the machine's screen (a
        text screen asking for the password; VT switching is locked meanwhile) until the
        user logs in there, which brings the desktop back to the monitors and ends the
        remote connection. Someone else using the machine at that moment still means
        `refuse`. Ctrl+Alt+Del on the guard's screen does nothing; the power button still
        does what logind is set to do. See docs/spikes/S7.md.
      '';
    };

    seatSessions = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = ''
        With {option}`services.plsrdp.conflictPolicy` `takeover`: start a remote login's
        new session on the machine's own display (when nobody else has a desktop there),
        locked on the monitors for a moment and then held by plsrdp-guard, instead of on
        KWin's virtual backend. Logging in at the machine then brings it to the monitors,
        and a later remote login takes it back: one desktop, used from either side.
        Sessions without a seat are still used when someone else has a desktop on the
        machine, or the machine has no display.
      '';
    };

    softwareRendering = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = ''
        Let remote sessions render with Mesa's llvmpipe when the host has no GPU render
        node. KWin's software device needs read-write access to /dev/udmabuf, which
        systemd only grants (via uaccess) to sessions on a physical seat; remote sessions
        have no seat. This loads udmabuf and makes it mode 0666, the same access GPU
        render nodes already have. Without a render device KWin falls back to QPainter
        compositing, which cannot screencast.
      '';
    };

    clipboard.enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = ''
        Sync the clipboard (plain text) between the remote session and the browser.
        Turn off where copying data out of (or into) sessions is not allowed.
      '';
    };

    audio.enable = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = ''
        Play the remote session's sound on the client (RDP audio output, 16-bit stereo PCM
        at 48 kHz: about 1.5 Mbit/s while something plays). The session gets a "Remote
        audio" output device, which applications use by default. Needs PipeWire
        ({option}`services.pipewire.enable`, on with Plasma by default).
      '';
    };

    idleLogoutMinutes = lib.mkOption {
      type = lib.types.nullOr (lib.types.ints.between 1 525600);
      default = null;
      example = 120;
      description = ''
        Log a remote session out once no client has been connected to it for this many
        minutes, as if the user had logged out (unsaved work is lost the same way).
        `null` keeps sessions until the user logs out.
      '';
    };

    h264 = {
      enable = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = ''
          Send the screen as H.264 video (AVC420 over the RDP graphics pipeline) to clients
          that can decode it: browsers with WebCodecs H.264 support. Others get bitmaps.
          Encoding costs CPU in each connected session.
        '';
      };
      bitrateKbps = lib.mkOption {
        type = lib.types.ints.between 100 1000000;
        default = 10000;
        description = "Target H.264 bitrate in kbit/s.";
      };
      encoder = lib.mkOption {
        type = lib.types.enum [
          "auto"
          "vaapi"
          "software"
        ];
        default = "auto";
        description = ''
          Which encoder makes the H.264 stream. `vaapi` encodes on the GPU through VA-API
          (FFmpeg's h264_vaapi) on {option}`services.plsrdp.h264.vaapiDevice`; its driver
          must be installed (Mesa's, from {option}`hardware.graphics.enable`, covers AMD;
          Intel needs `intel-media-driver` in {option}`hardware.graphics.extraPackages`).
          Without a working device, clients get bitmaps. `software` uses OpenH264 on the
          CPU. `auto` tries VA-API and falls back to OpenH264.
        '';
      };
      vaapiDevice = lib.mkOption {
        type = lib.types.path;
        default = "/dev/dri/renderD128";
        description = "DRM render node for VA-API encoding.";
      };
    };

    rdp = {
      enable = lib.mkOption {
        type = lib.types.bool;
        default = false;
        description = ''
          Also accept native RDP clients (FreeRDP, Remmina, ...) on
          {option}`services.plsrdp.rdp.port`. They log in with the user's password, which
          plsrdp checks like the web login, and are then redirected to the user's session.
          The client must allow TLS security (FreeRDP: `/sec:tls`) and send the password
          itself: NLA (CredSSP) is not offered, because it would need the password hash
          and PAM only checks passwords. TLS uses {option}`services.plsrdp.tls`.
        '';
      };
      port = lib.mkOption {
        type = lib.types.port;
        default = 3389;
        description = "TCP port for native RDP clients.";
      };
    };

    openFirewall = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = ''
        Open {option}`services.plsrdp.port` (and {option}`services.plsrdp.rdp.port`, when
        native RDP is on) in the firewall.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = (cfg.tls.certFile == null) == (cfg.tls.keyFile == null);
        message = "services.plsrdp.tls.certFile and keyFile must be set together.";
      }
      {
        assertion = config.services.desktopManager.plasma6.enable;
        message = "services.plsrdp requires services.desktopManager.plasma6.enable.";
      }
      {
        assertion = cfg.oauth.enable -> cfg.allowedUsers != [ ];
        message = "services.plsrdp.oauth lets in only users listed in services.plsrdp.allowedUsers, which is empty.";
      }
    ];

    # A display manager normally enables this. Without it KWin finds no EGL vendor and aborts.
    hardware.graphics.enable = lib.mkDefault true;

    boot.kernelModules = lib.mkIf cfg.softwareRendering [ "udmabuf" ];
    services.udev.extraRules = lib.mkIf cfg.softwareRendering ''
      KERNEL=="udmabuf", MODE="0666"
    '';

    # Logging in at the display manager (SDDM or Plasma Login Manager) while the user has
    # a plsrdp session: a session on the seat comes back to the monitors, one without a
    # seat is ended first, as both would run Plasma in the same systemd user manager (S4).
    # After the password check ("login" is included at order 10100), before the session
    # starts.
    security.pam.services =
      lib.genAttrs dmPamServices (_: {
        rules.account.plsrdp = {
          control = "required";
          modulePath = "${config.security.pam.package}/lib/security/pam_exec.so";
          args = [
            "quiet"
            "${lib.getExe' cfg.package "plsrdp-pam-hook"}"
            "--loginctl"
            loginctl
            "--systemctl"
            systemctl
          ];
          order = 10500;
        };
      })
      // {
        plsrdp = {
          startSession = true; # pam_systemd: logind session + user@.service
          setLoginUid = true;
          kwallet.enable = lib.mkDefault true;
        };
        # The password asked on plsrdp-guard's screen: authentication and account only.
        plsrdp-guard = lib.mkIf takeover { };
      };

    # Switch KWin to the virtual backend for plsrdp sessions only. Must stay a drop-in:
    # replacing the unit loses BusName= (implicit Type=dbus), and Plasma then starts
    # before WAYLAND_DISPLAY exists.
    systemd.user.services.plasma-kwin_wayland = {
      overrideStrategy = "asDropin";
      serviceConfig.ExecStart = [
        ""
        "${kwinLauncher}"
      ];
    };

    # Per-session capture, input and RDP server, running as the user. It registers with
    # plsrdpd, which hands it connections after redeeming a one-time token.
    systemd.user.services.plsrdp-agent = {
      description = "plsrdp session agent";
      wantedBy = [ "plasma-workspace-wayland.target" ];
      partOf = [ "graphical-session.target" ];
      after = [
        "plasma-kwin_wayland.service"
        "pipewire.service"
      ];
      wants = [ "pipewire.service" ];
      environment = {
        PLSRDP_AGENT_SOCKET = agentSocket;
        PLSRDP_TAKEOVER = lib.boolToString takeover;
        PLSRDP_CLIPBOARD = lib.boolToString cfg.clipboard.enable;
        PLSRDP_AUDIO = lib.boolToString cfg.audio.enable;
        PLSRDP_H264 = lib.boolToString cfg.h264.enable;
        PLSRDP_H264_BITRATE_KBPS = toString cfg.h264.bitrateKbps;
        PLSRDP_H264_ENCODER = cfg.h264.encoder;
        PLSRDP_VAAPI_DEVICE = toString cfg.h264.vaapiDevice;
      }
      // lib.optionalAttrs (cfg.idleLogoutMinutes != null) {
        PLSRDP_IDLE_LOGOUT_MINUTES = toString cfg.idleLogoutMinutes;
      };
      serviceConfig = {
        # Runs in every Plasma session; it asks logind what kind of session it is in and
        # exits at once (successfully) in one plsrdp does not serve.
        ExecStart = lib.getExe' cfg.package "plsrdp-agent";
        Restart = "on-failure";
        RestartSec = 2;

        # The agent runs as the user and can do what the user can in the session anyway;
        # this only narrows what a compromised agent can reach beyond that. No mount or
        # user namespacing: it would hide the real owner of /run/plsrdp, which the agent
        # checks before trusting the registry.
        NoNewPrivileges = true;
        RestrictAddressFamilies = [ "AF_UNIX" ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [
          "@system-service"
          "~@privileged"
        ];
        SystemCallErrorNumber = "EPERM";
        UMask = "0077";
      };
    };

    systemd.sockets.plsrdp-helper = {
      description = "plsrdp root helper socket";
      wantedBy = [ "sockets.target" ];
      listenStreams = [ helperSocket ];
      socketConfig = {
        SocketUser = "root";
        SocketGroup = "plsrdp";
        SocketMode = "0660";
      };
    };

    # Root. Deliberately without namespace/seccomp sandboxing: user sessions are its
    # descendants and would inherit it (see docs/security.md).
    systemd.services.plsrdp-helper = {
      description = "plsrdp root helper (PAM and session creation)";
      requires = [ "plsrdp-helper.socket" ];
      after = [
        "plsrdp-helper.socket"
        "systemd-logind.service"
        "systemd-user-sessions.service"
      ];
      environment = {
        PLSRDP_SESSION_COMMAND = "${sessionCommand}";
        PLSRDP_LOGINCTL = loginctl;
        PLSRDP_SYSTEMCTL = systemctl;
        PLSRDP_TAKEOVER = lib.boolToString takeover;
        PLSRDP_SEAT_SESSIONS = lib.boolToString cfg.seatSessions;
        PLSRDP_ALLOWED_USERS = lib.concatStringsSep "," cfg.allowedUsers;
        PLSRDP_DAEMON_USER = "plsrdp";
      }
      // lib.optionalAttrs cfg.oauth.enable {
        PLSRDP_OAUTH_ISSUER = cfg.oauth.issuer;
        PLSRDP_OAUTH_CLIENT_ID = cfg.oauth.clientId;
        PLSRDP_OAUTH_TOKEN_URL = cfg.oauth.tokenUrl;
        PLSRDP_OAUTH_REDIRECT_URI = oauthRedirectUri;
        PLSRDP_OAUTH_USER = "plsrdp-oauth";
      };
      serviceConfig = {
        ExecStart = lib.getExe' cfg.package "plsrdp-helper";
        RuntimeDirectory = "plsrdp-helper";
        RuntimeDirectoryMode = "0700";
        # Workers holding sessions live in the session's scope; stopping the helper must not end them.
        KillMode = "process";
        Restart = "on-failure";
      };
    };

    # Holds the machine's screen while a desktop on it is used remotely (docs/spikes/S7.md).
    # Started by plsrdp-helper; exits once the user logs in at the machine or no desktop
    # is left there. Not restarted on a switch: it would only hold the seat again.
    systemd.services.plsrdp-guard = lib.mkIf takeover {
      description = "plsrdp seat guard (keeps desktops used remotely off the monitors)";
      after = [
        "systemd-logind.service"
        "display-manager.service"
      ];
      restartIfChanged = false;
      serviceConfig = {
        Type = "notify";
        ExecStart = lib.concatStringsSep " " [
          (lib.getExe' cfg.package "plsrdp-guard")
          "--loginctl"
          loginctl
          "--busctl"
          "${config.systemd.package}/bin/busctl"
        ];
        Restart = "on-failure";
        RestartSec = 1;
      };
    };

    # Ctrl+Alt+Del on plsrdp-guard's text screen must not reboot and end the desktop it
    # holds. A runtime mask of ctrl-alt-del.target cannot do it on NixOS (units in /etc
    # win over /run), so Ctrl+Alt+Del starts this target, which reboots only while no
    # guard holds the seat. The guard's mark outlives a crashed guard, like its VT lock.
    systemd.ctrlAltDelUnit = lib.mkIf takeover "plsrdp-ctrl-alt-del.target";
    systemd.targets.plsrdp-ctrl-alt-del = lib.mkIf takeover {
      description = "Ctrl+Alt+Del (reboot, unless plsrdp-guard holds the seat)";
      wants = [ "plsrdp-ctrl-alt-del.service" ];
      unitConfig.DefaultDependencies = false;
    };
    systemd.services.plsrdp-ctrl-alt-del = lib.mkIf takeover {
      description = "Reboot on Ctrl+Alt+Del unless plsrdp-guard holds the seat";
      unitConfig.DefaultDependencies = false;
      serviceConfig.Type = "oneshot";
      script = ''
        if [ -e /run/plsrdp-guard/holding ]; then
          echo "Ctrl+Alt+Del ignored: plsrdp-guard holds the seat"
          exit 0
        fi
        exec ${systemctl} start --no-block --job-mode=replace-irreversibly reboot.target
      '';
    };
    # Otherwise systemd force-reboots on 7 presses within 2 s, whatever the unit does.
    systemd.settings.Manager.CtrlAltDelBurstAction = lib.mkIf takeover "none";

    users.users.plsrdp = {
      isSystemUser = true;
      group = "plsrdp";
      description = "plsrdp web daemon";
    };
    users.groups.plsrdp = { };

    # Runs the part of plsrdp-helper that talks to the OAuth provider. Not plsrdpd's user:
    # that one must not be able to tamper with the answer.
    users.users.plsrdp-oauth = lib.mkIf cfg.oauth.enable {
      isSystemUser = true;
      group = "plsrdp-oauth";
      description = "plsrdp OAuth client";
    };
    users.groups.plsrdp-oauth = lib.mkIf cfg.oauth.enable { };

    networking.firewall.allowedTCPPorts = lib.mkIf cfg.openFirewall (
      [ cfg.port ] ++ lib.optional cfg.rdp.enable cfg.rdp.port
    );

    systemd.services.plsrdpd = {
      description = "plsrdp web daemon";
      wantedBy = [ "multi-user.target" ];
      after = [
        "network.target"
        "plsrdp-helper.socket"
      ];
      wants = [ "plsrdp-helper.socket" ];
      environment = {
        PLSRDP_HELPER_SOCKET = helperSocket;
        PLSRDP_AGENT_SOCKET = agentSocket;
        PLSRDP_WEB_DIR = "${cfg.webPackage}/share/plsrdp/web";
        PLSRDP_DEFAULT_WIDTH = toString cfg.defaultResolution.width;
        PLSRDP_DEFAULT_HEIGHT = toString cfg.defaultResolution.height;
        PLSRDP_CLIPBOARD = lib.boolToString cfg.clipboard.enable;
        PLSRDP_AUDIO = lib.boolToString cfg.audio.enable;
        PLSRDP_LISTEN =
          if lib.hasInfix ":" cfg.listenAddress then
            "[${cfg.listenAddress}]:${toString cfg.port}"
          else
            "${cfg.listenAddress}:${toString cfg.port}";
      }
      // lib.optionalAttrs cfg.rdp.enable {
        PLSRDP_RDP_LISTEN =
          if lib.hasInfix ":" cfg.listenAddress then
            "[${cfg.listenAddress}]:${toString cfg.rdp.port}"
          else
            "${cfg.listenAddress}:${toString cfg.rdp.port}";
      }
      // lib.optionalAttrs (cfg.tls.certFile != null) {
        PLSRDP_TLS_CERT = toString cfg.tls.certFile;
        PLSRDP_TLS_KEY = toString cfg.tls.keyFile;
      }
      // lib.optionalAttrs cfg.oauth.enable {
        PLSRDP_OAUTH_CLIENT_ID = cfg.oauth.clientId;
        PLSRDP_OAUTH_AUTHORIZE_URL = cfg.oauth.authorizeUrl;
        PLSRDP_OAUTH_REDIRECT_URI = oauthRedirectUri;
        PLSRDP_OAUTH_NAME = cfg.oauth.name;
      };
      serviceConfig = {
        ExecStart = lib.getExe' cfg.package "plsrdpd";
        User = "plsrdp";
        Group = "plsrdp";
        StateDirectory = "plsrdp";
        StateDirectoryMode = "0700";
        # Holds the agent registry socket. Agents check that its owner is who they talk to,
        # so it must not be writable by anyone else.
        RuntimeDirectory = "plsrdp";
        RuntimeDirectoryMode = "0755";
        Restart = "on-failure";

        AmbientCapabilities = [ "CAP_NET_BIND_SERVICE" ];
        CapabilityBoundingSet = [ "CAP_NET_BIND_SERVICE" ];
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectKernelLogs = true;
        ProtectControlGroups = true;
        ProtectClock = true;
        ProtectHostname = true;
        ProtectProc = "invisible";
        RestrictAddressFamilies = [
          "AF_INET"
          "AF_INET6"
          "AF_UNIX"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        RemoveIPC = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [
          "@system-service"
          "~@privileged"
          "~@resources"
        ];
        UMask = "0077";
      };
    };
  };
}
