// plsrdp web client: log in, then connect IronRDP's web component through plsrdpd's
// RDCleanPath gateway (/rdp) with the one-time token from /login (user name and password) or
// /login/oauth (an authorization code from the OAuth provider, services.plsrdp.oauth).

import type { IronError, UserInteraction } from "iron-remote-desktop";
import type * as Rdp from "iron-remote-desktop-rdp";

// The vendored modules plsrdpd serves (nix/packages/plsrdp), loaded at run time and typed
// by their packages' declarations. Named through variables so the build leaves them be.
const CORE_MODULE: string = "/vendor/iron-remote-desktop.js";
const RDP_MODULE: string = "/vendor/iron-remote-desktop-rdp.js";

type RdpModule = typeof Rdp;

/** <iron-remote-desktop> (CORE_MODULE): given the protocol backend, it fires "ready". */
interface IronRemoteDesktopElement extends HTMLElement {
  module: RdpModule["Backend"];
}

declare global {
  interface Window {
    webkitAudioContext?: typeof AudioContext;
  }
  interface HTMLElementTagNameMap {
    "iron-remote-desktop": IronRemoteDesktopElement;
  }
}

interface SessionSize {
  width: number;
  height: number;
  scale: number;
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null;
}

function byId<T extends HTMLElement>(id: string, type: new () => T): T {
  const el = document.getElementById(id);
  if (!(el instanceof type)) throw new Error(`#${id} is missing`);
  return el;
}

const form = byId("login", HTMLFormElement);
const statusLine = byId("status", HTMLElement);
const desktop = byId("desktop", HTMLElement);

function field(name: string): HTMLInputElement {
  const el = form.elements.namedItem(name);
  if (!(el instanceof HTMLInputElement)) throw new Error(`form field ${name} is missing`);
  return el;
}

const usernameField = field("username");
const passwordField = field("password");
const oauthButton = byId("oauth", HTMLButtonElement);
const buttons = form.querySelectorAll("button");

function say(text: string, isError = false): void {
  statusLine.textContent = text;
  statusLine.classList.toggle("error", isError);
}

function showLogin(message: string, isError: boolean): void {
  desktop.hidden = true;
  desktop.replaceChildren();
  form.hidden = false;
  say(message || "", isError);
  usernameField.focus();
}

/**
 * The session size: the browser viewport in device pixels. The width is rounded down to a
 * multiple of 8, as the agent does for KWin's CVT modes, so the desktop fills the window.
 * `scale` is the device pixel ratio as RDP's desktop scale factor (percent, 100..500): the
 * session scales its desktop by it, so it looks as large as the page around it.
 */
function viewportSize(): SessionSize {
  const dpr = window.devicePixelRatio || 1;
  const px = (n: number): number => Math.min(8192, Math.max(200, Math.floor(n * dpr)));
  const scale = Math.min(500, Math.max(100, Math.round(dpr * 100)));
  return { width: px(window.innerWidth) & ~7, height: px(window.innerHeight), scale };
}

/** Follow the browser window: ask for a new session size once resizing settles. */
function followWindow(ui: UserInteraction): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let last = viewportSize();
  const onResize = (): void => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      const size = viewportSize();
      if (size.width === last.width && size.height === last.height && size.scale === last.scale) return;
      last = size;
      ui.resize(size.width, size.height, size.scale);
    }, 400);
  };
  window.addEventListener("resize", onResize);
  return () => {
    clearTimeout(timer);
    window.removeEventListener("resize", onResize);
  };
}

/** The audio callback's messages (IronRDP's README, Audio playback). */
type AudioMessage =
  | { type: "wave"; channels: number; sampleRate: number; data: Uint8Array }
  | { type: "volume"; left: number; right: number }
  | { type: "close" };

function audioMessage(msg: unknown): AudioMessage | null {
  if (!isRecord(msg)) return null;
  switch (msg.type) {
    case "wave": {
      const { channels, sampleRate, data } = msg;
      if (typeof channels !== "number" || typeof sampleRate !== "number" || !(data instanceof Uint8Array)) return null;
      return { type: "wave", channels, sampleRate, data };
    }
    case "volume": {
      const { left, right } = msg;
      if (typeof left !== "number" || typeof right !== "number") return null;
      return { type: "volume", left, right };
    }
    case "close":
      return { type: "close" };
    default:
      return null;
  }
}

interface AudioPlayer {
  onMessage(msg: unknown): void;
  resume(): void;
  close(): void;
}

/**
 * Plays the session's audio: blocks of interleaved 16-bit PCM (the only format the web
 * client accepts), scheduled back to back on a Web Audio clock. Created during the login
 * click, since browsers only let a page start audio in response to the user.
 */
function audioPlayer(): AudioPlayer | null {
  const Ctx = window.AudioContext || window.webkitAudioContext;
  if (!Ctx) return null;
  let ctx: AudioContext;
  try {
    ctx = new Ctx({ latencyHint: "interactive" });
  } catch (e) {
    console.warn("no audio:", e);
    return null;
  }
  const gain = ctx.createGain();
  gain.connect(ctx.destination);
  // Seconds of audio buffered ahead: enough to ride out network jitter, little enough
  // that the sound stays with the picture. Blocks that would queue beyond MAX are dropped.
  const LEAD = 0.08;
  const MAX = 0.4;
  let next = 0;
  return {
    onMessage(raw) {
      const msg = audioMessage(raw);
      if (!msg) return;
      if (msg.type === "wave") {
        const channels = msg.channels;
        const data = msg.data;
        const frames = Math.floor(data.byteLength / (2 * channels));
        if (!frames) return;
        const now = ctx.currentTime;
        if (next < now) next = now + LEAD; // started, or fell behind (a stall)
        if (next > now + MAX) return;
        const buffer = ctx.createBuffer(channels, frames, msg.sampleRate);
        const pcm = new DataView(data.buffer, data.byteOffset, data.byteLength);
        for (let c = 0; c < channels; c++) {
          const out = buffer.getChannelData(c);
          for (let i = 0; i < frames; i++) out[i] = pcm.getInt16((i * channels + c) * 2, true) / 32768;
        }
        const source = ctx.createBufferSource();
        source.buffer = buffer;
        source.connect(gain);
        source.start(next);
        next += buffer.duration;
      } else if (msg.type === "volume") {
        gain.gain.value = Math.max(msg.left, msg.right);
      } else {
        next = 0;
      }
    },
    resume() {
      if (ctx.state === "suspended") ctx.resume().catch(() => {});
    },
    close() {
      ctx.close().catch(() => {});
    },
  };
}

async function loadClient(): Promise<RdpModule> {
  const [, rdp] = await Promise.all([
    import(CORE_MODULE) as Promise<unknown>,
    import(RDP_MODULE) as Promise<RdpModule>,
  ]);
  await rdp.init("INFO");
  return rdp;
}
let clientPromise: Promise<RdpModule> | null = null;

function isIronError(err: unknown): err is IronError {
  return isRecord(err) && typeof err.kind === "function";
}

function describe(err: unknown): string {
  if (isIronError(err)) {
    const details = typeof err.rdcleanpathDetails === "function" ? err.rdcleanpathDetails() : undefined;
    if (details && details.httpStatusCode === 401) return "The connection token expired. Log in again.";
    if (details && details.httpStatusCode === 503) return "The remote session did not start in time.";
    let text = "Connection failed";
    try { text += ": " + err.backtrace().split("\n")[0]; } catch { /* ignore */ }
    return text;
  }
  const message = isRecord(err) ? err.message : undefined;
  return "Connection failed: " + (message ? String(message) : String(err));
}

/** What to tell the user when the server ended the session (agent's RDP error codes). */
function farewell(reason: string): [string, boolean] {
  const r = String(reason || "");
  if (r.includes("logging off")) return ["You logged out.", false];
  if (r.includes("Another user connected")) return ["This session was opened in another window.", false];
  // RpcInitiatedDisconnectByuser: the user logged in at the machine itself (takeover).
  if (r.includes("in the user's session")) return ["You are using this desktop at the computer now. Log in here to take it back.", false];
  if (r.includes("administrative tool")) return ["The remote session service was restarted. Log in to reconnect.", false];
  if (r.includes("DWM")) return ["The remote desktop stopped unexpectedly. Log in to reconnect.", true];
  return [`Disconnected${r ? ": " + r : ""}. Log in to reconnect.`, false];
}

function isUserInteraction(v: unknown): v is UserInteraction {
  return isRecord(v) && typeof v.configBuilder === "function" && typeof v.connect === "function";
}

/** The web component's UserInteraction, from its "ready" event. */
function whenReady(el: IronRemoteDesktopElement): Promise<UserInteraction> {
  return new Promise((resolve, reject) =>
    el.addEventListener(
      "ready",
      (e) => {
        const detail: unknown = e instanceof CustomEvent ? e.detail : undefined;
        if (isRecord(detail) && isUserInteraction(detail.irgUserInteraction)) {
          resolve(detail.irgUserInteraction);
        } else {
          reject(new Error("the web client's ready event has no UserInteraction"));
        }
      },
      { once: true },
    ),
  );
}

async function connect(
  username: string,
  token: string,
  size: SessionSize,
  clipboard: boolean,
  player: AudioPlayer | null,
): Promise<string> {
  clientPromise ??= loadClient();
  const rdp = await clientPromise;

  const el = document.createElement("iron-remote-desktop");
  el.setAttribute("scale", "fit");
  el.setAttribute("flexcenter", "true");
  el.setAttribute("verbose", "false");
  const ready = whenReady(el);
  el.module = rdp.Backend;
  form.hidden = true;
  desktop.hidden = false;
  desktop.replaceChildren(el);
  const ui = await ready;

  const builder = ui.configBuilder()
    .withDestination("plsrdp") // ignored by plsrdpd; the token decides
    .withProxyAddress(`wss://${location.host}/rdp`)
    .withAuthToken(token)
    .withDesktopSize({ width: size.width, height: size.height })
    .withExtension(rdp.desktopScaleFactor(size.scale))
    .withExtension(rdp.enableCredssp(false))
    .withExtension(rdp.credentialsCallback(() => ({ username, password: token })))
    .withExtension(rdp.displayControl(true))
    // H.264 via WebCodecs where the browser can decode it (services.plsrdp.h264.enable).
    .withExtension(rdp.gfxH264(true));
  // The session's sound (services.plsrdp.audio.enable).
  if (player) builder.withExtension(rdp.audioPlayback((msg) => player.onMessage(msg)));
  const config = builder.build();
  // Plain-text clipboard sync, when the server allows it (services.plsrdp.clipboard.enable).
  ui.setEnableClipboard(clipboard);
  ui.setEnableAutoClipboard(clipboard);
  ui.setVisibility(true);
  const session = await ui.connect(config);
  el.focus();
  document.title = `${username} — plsrdp`;
  const unfollow = followWindow(ui);
  try {
    const end = await session.run();
    return end.reason();
  } finally {
    unfollow();
  }
}

/** /login's answer (plsrdpd): a token for /rdp, or why not. */
interface LoginReply {
  ok: boolean;
  message?: string;
  username: string;
  token: string;
  audio: boolean;
  clipboard: boolean;
}

function loginReply(body: unknown): LoginReply {
  const b = isRecord(body) ? body : {};
  return {
    ok: b.status === "ok" && typeof b.username === "string" && typeof b.token === "string",
    message: typeof b.message === "string" ? b.message : undefined,
    username: typeof b.username === "string" ? b.username : "",
    token: typeof b.token === "string" ? b.token : "",
    audio: b.audio === true,
    clipboard: b.clipboard === true,
  };
}

/** The login form as a urlencoded body (it has only text fields). */
function formBody(): URLSearchParams {
  const body = new URLSearchParams();
  for (const [name, value] of new FormData(form)) {
    if (typeof value === "string") body.append(name, value);
  }
  return body;
}

/** Browsers may only start audio from a user's action, so (also) start it on the next one. */
function resumeOnInput(player: AudioPlayer | null): () => void {
  const resume = (): void => player?.resume();
  const events = ["pointerdown", "keydown"] as const;
  for (const e of events) window.addEventListener(e, resume, { capture: true });
  return () => {
    for (const e of events) window.removeEventListener(e, resume, { capture: true });
  };
}

/** Post the credentials to `path`, then run the session until it ends. */
async function logIn(path: string, body: URLSearchParams): Promise<void> {
  const size = viewportSize();
  body.set("width", String(size.width));
  body.set("height", String(size.height));
  say("Logging in…");
  for (const b of buttons) b.disabled = true;
  const player = audioPlayer();
  player?.resume();
  const stopResuming = resumeOnInput(player);
  try {
    let reply: LoginReply;
    try {
      const r = await fetch(path, { method: "POST", body });
      reply = loginReply(await r.json().catch(() => ({})));
      if (!(r.ok && reply.ok)) {
        say(reply.message || `Login failed (${r.status}).`, true);
        return;
      }
    } catch {
      say("Could not reach the server.", true);
      return;
    } finally {
      for (const b of buttons) b.disabled = false;
      passwordField.value = "";
    }
    say("Connecting…");
    try {
      const reason = await connect(reply.username, reply.token, size, reply.clipboard, reply.audio ? player : null);
      showLogin(...farewell(reason));
    } catch (e) {
      console.error(e);
      showLogin(describe(e), true);
    }
  } finally {
    stopResuming();
    player?.close();
  }
}

/** The OAuth provider and our client there (/login/options). */
interface OAuthOptions {
  name: string;
  authorizeUrl: string;
  clientId: string;
  redirectUri: string;
}

function oauthOptions(body: unknown): OAuthOptions | null {
  const o = isRecord(body) ? body.oauth : undefined;
  if (!isRecord(o)) return null;
  const { name, authorize_url: authorizeUrl, client_id: clientId, redirect_uri: redirectUri } = o;
  if (
    typeof name !== "string" || typeof authorizeUrl !== "string" ||
    typeof clientId !== "string" || typeof redirectUri !== "string"
  ) return null;
  return { name, authorizeUrl, clientId, redirectUri };
}

/** What has to survive the trip to the provider and back: kept in this tab only. */
interface PendingOAuth {
  state: string;
  nonce: string;
  verifier: string;
}
const PENDING_KEY = "plsrdp-oauth";

function base64url(bytes: Uint8Array): string {
  return btoa(String.fromCharCode(...bytes)).replaceAll("+", "-").replaceAll("/", "_").replaceAll("=", "");
}

function randomString(): string {
  return base64url(crypto.getRandomValues(new Uint8Array(32)));
}

/** Go to the provider (authorization code flow with PKCE). */
async function startOAuth(o: OAuthOptions): Promise<void> {
  // The provider only sends people back to that address, and what we keep here stays with
  // this one. So under another name, continue there.
  const home = new URL("/", o.redirectUri);
  if (home.origin !== location.origin) {
    location.assign(home);
    return;
  }
  const pending: PendingOAuth = { state: randomString(), nonce: randomString(), verifier: randomString() };
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(pending.verifier));
  sessionStorage.setItem(PENDING_KEY, JSON.stringify(pending));
  const url = new URL(o.authorizeUrl);
  for (const [k, v] of Object.entries({
    response_type: "code",
    client_id: o.clientId,
    redirect_uri: o.redirectUri,
    scope: "openid profile",
    state: pending.state,
    nonce: pending.nonce,
    code_challenge: base64url(new Uint8Array(digest)),
    code_challenge_method: "S256",
  })) url.searchParams.set(k, v);
  location.assign(url);
}

/** The login this tab started, forgotten once read: a code works only once. */
function takePending(): PendingOAuth | null {
  const stored = sessionStorage.getItem(PENDING_KEY);
  sessionStorage.removeItem(PENDING_KEY);
  if (stored === null) return null;
  const p: unknown = JSON.parse(stored);
  if (!isRecord(p)) return null;
  const { state, nonce, verifier } = p;
  if (typeof state !== "string" || typeof nonce !== "string" || typeof verifier !== "string") return null;
  return { state, nonce, verifier };
}

/** Back from the provider (/oauth/callback): log in with the code it gave us. */
async function finishOAuth(): Promise<void> {
  const params = new URLSearchParams(location.search);
  // The code goes out of the address bar and the history.
  history.replaceState(null, "", "/");
  const pending = takePending();
  // Someone else's link could otherwise log this browser in to their desktop.
  if (!pending || params.get("state") !== pending.state) {
    say("This login was not started here. Try again.", true);
    return;
  }
  const code = params.get("code");
  if (!code) {
    say("The login was cancelled or refused.", true);
    return;
  }
  await logIn("/login/oauth", new URLSearchParams({ code, verifier: pending.verifier, nonce: pending.nonce }));
}

/** Offer the OAuth provider, if there is one. */
async function offerOAuth(): Promise<void> {
  const r = await fetch("/login/options");
  const o = oauthOptions(await r.json());
  if (!o) return;
  oauthButton.textContent = `Log in with ${o.name}`;
  oauthButton.hidden = false;
  oauthButton.addEventListener("click", () => {
    startOAuth(o).catch((e: unknown) => {
      console.error(e);
      say("Could not start the login.", true);
    });
  });
}

form.hidden = false;
usernameField.focus();

form.addEventListener("submit", (ev) => {
  ev.preventDefault();
  void logIn("/login", formBody());
});

offerOAuth().catch((e: unknown) => console.warn("no login options:", e));
if (location.pathname === "/oauth/callback") void finishOAuth();
