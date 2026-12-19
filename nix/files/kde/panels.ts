// Plasma desktop script (org.kde.PlasmaShell.evaluateScript): gives every screen
// exactly one panel matching `layout` (prepended by profiles/workstation/panels.nix;
// the API and the layout's type are in plasma.d.ts).
//
// A screen's panel is kept when it's the only one there and has the declared widgets
// in the declared order. Its properties and the declared widget settings are then
// reapplied in place. Otherwise the screen's panels are removed and the panel is
// built anew. Task manager launchers (pinned apps) are never declared: a rebuilt
// panel takes over the launchers of the one it replaces.

function widgetsInOrder(panel: PlasmaContainment): PlasmaWidget[] {
  const byId: Record<string, PlasmaWidget> = {};
  panel.widgets().forEach((w) => {
    byId[w.id] = w;
  });
  panel.currentConfigGroup = ["General"];
  const order = String(panel.readConfig("AppletOrder", ""))
    .split(";")
    .filter((id) => id !== "" && byId[id]);
  const ordered = order.map((id) => byId[id]);
  // AppletOrder is missing on a panel nobody rearranged, and misses widgets
  // added since; those sort by id, which is creation order
  panel
    .widgets()
    .filter((w) => order.indexOf(String(w.id)) < 0)
    .sort((a, b) => a.id - b.id)
    .forEach((w) => ordered.push(w));
  return ordered;
}

function matches(panel: PlasmaContainment): boolean {
  const types = widgetsInOrder(panel).map((w) => w.type);
  return types.join(",") === layout.widgets.map((w) => w.plugin).join(",");
}

function readLaunchers(panel: PlasmaContainment): PlasmaConfigValue | undefined {
  for (const w of panel.widgets()) {
    if (w.type === "org.kde.plasma.icontasks" || w.type === "org.kde.plasma.taskmanager") {
      w.currentConfigGroup = ["General"];
      return w.readConfig("launchers");
    }
  }
  return undefined;
}

function configure(panel: Panel, screen: number): void {
  panel.screen = screen;
  panel.location = layout.location;
  panel.height = layout.height;
  panel.hiding = layout.hiding;
  panel.floating = layout.floating;
  panel.alignment = layout.alignment;
  panel.lengthMode = layout.lengthMode;

  widgetsInOrder(panel).forEach((w, i) => {
    const want = layout.widgets[i];
    if (want.globalShortcut !== undefined) {
      w.globalShortcut = want.globalShortcut;
    }
    const config = want.config ?? {};
    for (const group in config) {
      w.currentConfigGroup = group.split("/");
      for (const key in config[group]) {
        w.writeConfig(key, config[group][key]);
      }
    }
  });
}

function build(screen: number, launchers: PlasmaConfigValue | undefined): Panel {
  const panel = new Panel("org.kde.panel");
  panel.screen = screen;
  layout.widgets.forEach((want) => {
    const w = panel.addWidget(want.plugin);
    if (launchers !== undefined && (want.plugin === "org.kde.plasma.icontasks" || want.plugin === "org.kde.plasma.taskmanager")) {
      w.currentConfigGroup = ["General"];
      w.writeConfig("launchers", launchers);
    }
  });
  return panel;
}

// Before the shell has loaded its containments there's nothing to compare against,
// and building now would duplicate every panel. The runner retries.
if (desktops().length === 0) {
  print("not-ready");
} else {
  for (let screen = 0; screen < screenCount; screen++) {
    const onScreen = panels().filter((p) => p.screen === screen);
    if (onScreen.length === 1 && matches(onScreen[0])) {
      configure(onScreen[0], screen);
      print("screen " + screen + ": kept panel " + onScreen[0].id + "\n");
      continue;
    }
    let launchers: PlasmaConfigValue | undefined;
    for (const p of onScreen) {
      if (launchers === undefined) {
        launchers = readLaunchers(p);
      }
      p.remove();
    }
    const panel = build(screen, launchers);
    configure(panel, screen);
    print(
      "screen " + screen + ": replaced " + onScreen.length + " panel(s) with panel " + panel.id + "\n",
    );
  }
  print("ok");
}
