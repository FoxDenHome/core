function gonorm
    set-led --led chromeos:multicolor:charging --trigger default
    set-led --led chromeos:white:power --trigger default

    set_screen_backlight 40
    set_kb_backlight 100

    if ! is_on_battery
        powerprofilesctl set balanced
    end

    if which dimland 2>/dev/null >/dev/null
        dimland stop || true
    end

    kscreen-doctor output.eDP-1.autoBrightness.enable
end
