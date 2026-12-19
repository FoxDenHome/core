// plsrdp web client: log in, then connect IronRDP's web component through plsrdpd's
// RDCleanPath gateway (/rdp) with the one-time token from /login.

const form = document.getElementById("login");
const statusLine = document.getElementById("status");
const desktop = document.getElementById("desktop");

function say(text, isError = false) {
  statusLine.textContent = text;
  statusLine.classList.toggle("error", isError);
}

function showLogin(message, isError) {
  desktop.hidden = true;
  desktop.replaceChildren();
  form.hidden = false;
  say(message || "", isError);
  form.username.focus();
}

/**
 * The session size: the browser viewport in device pixels. The width is rounded down to a
 * multiple of 8, as the agent does for KWin's CVT modes, so the desktop fills the window.
 * `scale` is the device pixel ratio as RDP's desktop scale factor (percent, 100..500): the
 * session scales its desktop by it, so it looks as large as the page around it.
 */
function viewportSize() {
  const dpr = window.devicePixelRatio || 1;
  const px = (n) => Math.min(8192, Math.max(200, Math.floor(n * dpr)));
  const scale = Math.min(500, Math.max(100, Math.round(dpr * 100)));
  return { width: px(window.innerWidth) & ~7, height: px(window.innerHeight), scale };
}

/** Follow the browser window: ask for a new session size once resizing settles. */
function followWindow(ui) {
  let timer = null;
  let last = viewportSize();
  const onResize = () => {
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

/**
 * Plays the session's audio: blocks of interleaved 16-bit PCM (the only format the web
 * client accepts), scheduled back to back on a Web Audio clock. Created during the login
 * click, since browsers only let a page start audio in response to the user.
 */
function audioPlayer() {
  const Ctx = window.AudioContext || window.webkitAudioContext;
  if (!Ctx) return null;
  let ctx;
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
    onMessage(msg) {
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
      } else if (msg.type === "close") {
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

async function loadClient() {
  const [, rdp] = await Promise.all([
    import("/vendor/iron-remote-desktop.js"),
    import("/vendor/iron-remote-desktop-rdp.js"),
  ]);
  await rdp.init("INFO");
  return rdp;
}
let clientPromise = null;

function describe(err) {
  if (err && typeof err.kind === "function") {
    const details = typeof err.rdcleanpathDetails === "function" ? err.rdcleanpathDetails() : undefined;
    if (details && details.httpStatusCode === 401) return "The connection token expired. Log in again.";
    if (details && details.httpStatusCode === 503) return "The remote session did not start in time.";
    let text = "Connection failed";
    try { text += ": " + err.backtrace().split("\n")[0]; } catch (_) { /* ignore */ }
    return text;
  }
  return "Connection failed: " + (err && err.message ? err.message : String(err));
}

/** What to tell the user when the server ended the session (agent's RDP error codes). */
function farewell(reason) {
  const r = String(reason || "");
  if (r.includes("logging off")) return ["You logged out.", false];
  if (r.includes("Another user connected")) return ["This session was opened in another window.", false];
  // RpcInitiatedDisconnectByuser: the user logged in at the machine itself (takeover).
  if (r.includes("in the user's session")) return ["You are using this desktop at the computer now. Log in here to take it back.", false];
  if (r.includes("administrative tool")) return ["The remote session service was restarted. Log in to reconnect.", false];
  if (r.includes("DWM")) return ["The remote desktop stopped unexpectedly. Log in to reconnect.", true];
  return [`Disconnected${r ? ": " + r : ""}. Log in to reconnect.`, false];
}

async function connect(username, token, size, clipboard, player) {
  clientPromise ??= loadClient();
  const rdp = await clientPromise;

  const el = document.createElement("iron-remote-desktop");
  el.setAttribute("scale", "fit");
  el.setAttribute("flexcenter", "true");
  el.setAttribute("verbose", "false");
  const ready = new Promise((resolve) => el.addEventListener("ready", (e) => resolve(e.detail.irgUserInteraction), { once: true }));
  el.module = rdp.Backend;
  form.hidden = true;
  desktop.hidden = false;
  desktop.replaceChildren(el);
  const ui = await ready;

  let config = ui.configBuilder()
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
  if (player) config.withExtension(rdp.audioPlayback((msg) => player.onMessage(msg)));
  config = config.build();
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

form.hidden = false;
form.username.focus();

form.addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const size = viewportSize();
  form.width.value = size.width;
  form.height.value = size.height;
  say("Logging in…");
  form.querySelector("button").disabled = true;
  // Audio may only start from a user's action; this submit is one.
  const player = audioPlayer();
  player?.resume();
  let body;
  try {
    const r = await fetch("/login", { method: "POST", body: new URLSearchParams(new FormData(form)) });
    body = await r.json().catch(() => ({}));
    if (!(r.ok && body.status === "ok")) {
      say(body.message || `Login failed (${r.status}).`, true);
      player?.close();
      return;
    }
  } catch (e) {
    say("Could not reach the server.", true);
    player?.close();
    return;
  } finally {
    form.querySelector("button").disabled = false;
    form.password.value = "";
  }
  say("Connecting…");
  try {
    const audio = body.audio === true ? player : (player?.close(), null);
    const reason = await connect(body.username, body.token, size, body.clipboard === true, audio);
    showLogin(...farewell(reason));
  } catch (e) {
    console.error(e);
    showLogin(describe(e), true);
  } finally {
    player?.close();
  }
});
