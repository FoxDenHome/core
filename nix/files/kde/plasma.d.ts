// The parts of Plasma's desktop scripting API (org.kde.PlasmaShell.evaluateScript,
// https://develop.kde.org/docs/plasma/scripting/api/) panels.ts uses, and the layout
// profiles/workstation/panels.nix prepends as `const layout = …;`.

type PlasmaConfigValue = string | number | boolean | string[];

interface PlasmaConfigurable {
  // The config group readConfig and writeConfig work in, as a path of groups
  currentConfigGroup: string[];
  readConfig(key: string, defaultValue?: PlasmaConfigValue): PlasmaConfigValue;
  writeConfig(key: string, value: PlasmaConfigValue): void;
}

interface PlasmaWidget extends PlasmaConfigurable {
  readonly id: number;
  readonly type: string;
  globalShortcut: string;
  remove(): void;
}

interface PlasmaContainment extends PlasmaConfigurable {
  readonly id: number;
  readonly type: string;
  screen: number;
  widgets(type?: string): PlasmaWidget[];
  addWidget(plugin: string): PlasmaWidget;
  remove(): void;
}

declare class Panel implements PlasmaContainment {
  constructor(plugin?: string);
  readonly id: number;
  readonly type: string;
  screen: number;
  location: string;
  height: number;
  hiding: string;
  floating: boolean;
  alignment: string;
  lengthMode: string;
  currentConfigGroup: string[];
  readConfig(key: string, defaultValue?: PlasmaConfigValue): PlasmaConfigValue;
  writeConfig(key: string, value: PlasmaConfigValue): void;
  widgets(type?: string): PlasmaWidget[];
  addWidget(plugin: string): PlasmaWidget;
  remove(): void;
}

declare const screenCount: number;
declare function desktops(): PlasmaContainment[];
declare function panels(): Panel[];
declare function print(text: string): void;

interface PanelLayoutWidget {
  plugin: string;
  globalShortcut?: string;
  // { "<group>[/<subgroup>]": { key: value } }
  config?: Record<string, Record<string, PlasmaConfigValue>>;
}

interface PanelLayout {
  location: string;
  height: number;
  hiding: string;
  floating: boolean;
  alignment: string;
  lengthMode: string;
  widgets: PanelLayoutWidget[];
}

declare const layout: PanelLayout;
