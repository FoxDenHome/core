# Google Cast: Playing Media on Chromecasts

`foxCast play -cast` plays a URL or local file on a Google Cast device
(Chromecast, Chromecast with Google TV, TVs with Cast built in, Nest speakers
and speaker groups) through the **Default Media Receiver**, Google's player
app every device has. It reuses `play`'s file server and Matroska transmux, so
the same files work as on AirPlay, within the device's codec support.

```bash
foxCast discover                                   # lists Cast devices after AirPlay ones
foxCast play -cast ./movie.mp4                     # pick a device
foxCast play -cast -target 10.0.0.30 /mnt/nas/movie.mkv
foxCast play -cast -target 10.0.0.31 -port 32187 song.flac   # a speaker group
```

Sources: Chromium's `cast_channel.proto` and `cast_message_util.cc` (the
channel and its message types), pychromecast (`socket_client.py`,
`controllers/media.py`; MIT), node-castv2's protocol description, and Google's
Web Receiver reference (`MediaInformation`, `LoadRequestData`) and "Supported
Media for Google Cast". foxCast's implementation has been tested against its
in-process receiver (`internal/cast/receiver.go`) only: no Cast hardware was
available.

`foxCast mirror -cast` (and `rtmp -cast`) mirror the screen and sound with
**Cast Streaming**, described [below](#screen-and-audio-mirroring-cast-streaming).

## Discovery

DNS-SD service `_googlecast._tcp`. Single devices listen on port 8009; a
speaker group is advertised by its leader on another port (from the SRV
record), and is played to like a device. TXT keys used:

| Key | Meaning |
|-----|---------|
| `id` | device UUID, 32 hex digits |
| `fn` | friendly name, e.g. `Living Room TV` (the instance name is `<model>-<id>`) |
| `md` | model, e.g. `Chromecast`, `Google Nest Mini`, `Google Cast Group` |
| `ca` | capability bits, decimal: 1 video out, 2 video in, 4 audio out, 8 audio in, 16 dev mode, 32 multizone group |
| `rs` | what is showing, e.g. `YouTube`; empty when idle |

Others (`cd`, `rm`, `ve`, `ic`, `st`, `bs`, `nf`) are not used.

## Channel

TLS to the device. The certificate is self-signed per device. Chrome
authenticates the device instead with the `urn:x-cast:com.google.cast.tp.deviceauth`
challenge, checked against Google's Cast root CA; pychromecast, like foxCast,
skips it. The device does not authenticate the sender.

Each message is a 4-byte big-endian length followed by a protobuf
`CastMessage` of at most 64 KiB:

| # | Field | Type |
|---|-------|------|
| 1 | `protocol_version` | enum, `CASTV2_1_0` = 0 |
| 2 | `source_id` | string |
| 3 | `destination_id` | string |
| 4 | `namespace` | string |
| 5 | `payload_type` | enum, `STRING` = 0, `BINARY` = 1 |
| 6 | `payload_utf8` | string (JSON) |
| 7 | `payload_binary` | bytes |

Fields 1–5 are proto2 `required`. Newer devices add 8 `continued` and 9
`remaining_length` for split messages; foxCast skips unknown fields.
`internal/cast/message.go` encodes these few fields itself instead of using a
protobuf library; its test vectors come from `protoc --encode`.

Endpoints are named by ID: the sender is `sender-0`, the receiver platform
`receiver-0`, and each running app has a `transportId`. Before anything else is
sent to an endpoint, the sender opens a **virtual connection** to it. A message
without one is dropped without a reply.

| Namespace | Messages |
|-----------|----------|
| `urn:x-cast:com.google.cast.tp.connection` | `CONNECT`, `CLOSE` (either side; the device sends it when an app stops) |
| `urn:x-cast:com.google.cast.tp.heartbeat` | `PING` / `PONG`, both directions. Senders ping every 5 s and give up after 30 s of silence |
| `urn:x-cast:com.google.cast.receiver` | `GET_STATUS`, `LAUNCH {appId}`, `STOP {sessionId}` → `RECEIVER_STATUS`, `LAUNCH_ERROR`, `INVALID_REQUEST` |
| `urn:x-cast:com.google.cast.media` | `LOAD`, `PLAY`, `PAUSE`, `SEEK`, `STOP`, `GET_STATUS` → `MEDIA_STATUS`, `LOAD_FAILED`, `LOAD_CANCELLED`, `INVALID_REQUEST`, `ERROR` |

Requests carry a `requestId`, echoed in the reply. Messages the device sends
on its own (status changes) carry `requestId` 0 and destination `*`.

## Playing media

1. `CONNECT` to `receiver-0`, `GET_STATUS`. If the Default Media Receiver
   (app ID `CC1AD845`) is already running, it is reused. Otherwise
   `LAUNCH`, then poll `GET_STATUS` until the app appears with a
   `transportId`.
2. `CONNECT` to the app's `transportId`.
3. `LOAD` to the transport:

   ```json
   {"type": "LOAD", "requestId": 3, "sessionId": "<app sessionId>",
    "autoplay": true, "currentTime": 0,
    "media": {"contentId": "http://10.0.0.2:41234/master.m3u8",
              "contentUrl": "http://10.0.0.2:41234/master.m3u8",
              "contentType": "application/x-mpegurl", "streamType": "BUFFERED",
              "hlsSegmentFormat": "fmp4", "hlsVideoSegmentFormat": "fmp4",
              "metadata": {"metadataType": 0, "title": "movie.mkv"}}}
   ```

   The reply is a `MEDIA_STATUS` whose `status[0].mediaSessionId` the later
   `PLAY`/`PAUSE`/`SEEK` commands name; or `LOAD_FAILED` with a
   `detailedErrorCode`.
4. Follow `MEDIA_STATUS` from the transport. Playback is over when that media
   session goes `IDLE` with an `idleReason`: `FINISHED` (the end), `CANCELLED`
   (stopped on the device), `INTERRUPTED` (another sender loaded something)
   or `ERROR`, which is usually preceded by an `ERROR` message with the
   detailed code. A `RECEIVER_STATUS` without the app, or a `CLOSE` from its
   transport, means the app was quit (the remote's Back or Home button).
5. On Ctrl+C, `STOP {sessionId}` on the receiver namespace quits the app, and
   the device returns to its ambient screen. This matches what AirPlay's
   `/stop` does. After `INTERRUPTED` the app belongs to the other sender and is
   left running.

### What to tell the receiver

- **`contentType`** decides the player: HLS (`application/x-mpegurl`) and DASH
  (`application/dash+xml`) go to the Web Receiver's adaptive player, anything
  else to a `<video>`/`<audio>` element (or an image). foxCast takes it from
  the file extension, else from the server's `Content-Type` (HEAD), else
  assumes `video/mp4`.
- **`hlsSegmentFormat`/`hlsVideoSegmentFormat`** default to MPEG-TS. For fMP4
  segments both must be `fmp4`, or the player fails to parse them. foxCast's
  transmux always produces fMP4. For a remote HLS URL foxCast reads the
  playlist (and the first variant of a master playlist) and sets `fmp4` when
  it has an `#EXT-X-MAP`.
- **CORS:** the Web Receiver runs as a page from `www.gstatic.com`, and its
  adaptive player fetches playlists and segments by script. The responses
  need `Access-Control-Allow-Origin`, or loading fails (`detailedErrorCode`
  311 for an HLS master playlist). foxCast's file server sends `*` and answers
  preflight requests. A remote HLS/DASH URL without CORS headers cannot be
  cast through the Default Media Receiver; progressive files (MP4, WebM, MP3)
  do not need them.

### Codecs

The Default Media Receiver plays what the device's decoder does. Every Cast
device plays H.264 and AAC/MP3/FLAC/Opus/Vorbis; HEVC, VP9, AV1, HDR and AC-3/E-AC-3
pass-through depend on the model (Chromecast with Google TV and Ultra: HEVC
and HDR; 1st–3rd generation Chromecast: H.264 and VP8 only). foxCast does not check
the model: transmuxed MKVs with HEVC video play only where it is supported.
Audio-only devices and groups play audio and ignore video tracks.

## Screen and audio mirroring (Cast Streaming)

```bash
foxCast mirror -cast -target 10.0.0.30          # screen and sound
foxCast mirror -cast -target 10.0.0.31 -audio-only   # a speaker (automatic for devices without a screen)
foxCast rtmp   -cast -target 10.0.0.30          # what OBS publishes
```

Sources: Open Screen (`cast/streaming`: `sender_session.cc`,
`offer_messages.cc`, `answer_messages.cc`, `impl/rtp_packetizer.cc`,
`impl/frame_crypto.cc`, `impl/sender_report_builder.cc`,
`impl/compound_rtcp_parser.cc`, `impl/sender_impl.cc`,
`impl/receiver_impl.cc`; BSD), the library Chrome's mirroring service
(`components/mirroring/service/openscreen_session_host.cc`) uses, and
Chromium's `media/cast/encoding`. The RTCP parser is tested with Open
Screen's own test packets. Like playback, mirroring has only been tested
against foxCast's receiver, which reassembles, decrypts and acknowledges what
it is sent. A stream it received from a live session decodes as H.264.

### Session

1. `LAUNCH` the Cast Streaming receiver: `0F5096E8` for screen and audio,
   `85CDB22F` for audio only. `CONNECT` to its transport.
2. Send an `OFFER` on `urn:x-cast:com.google.cast.webrtc`:

   ```json
   {"type": "OFFER", "seqNum": 3, "offer": {"castMode": "mirroring", "supportedStreams": [
     {"index": 0, "type": "audio_source", "codecName": "opus", "rtpProfile": "cast",
      "rtpPayloadType": 127, "ssrc": 1234, "targetDelay": 400,
      "aesKey": "<32 hex digits>", "aesIvMask": "<32 hex digits>",
      "timeBase": "1/48000", "channels": 2, "bitRate": 128000, "receiverRtcpEventLog": false},
     {"index": 1, "type": "video_source", "codecName": "h264", "rtpProfile": "cast",
      "rtpPayloadType": 96, "ssrc": 56789, "targetDelay": 400, "aesKey": "…", "aesIvMask": "…",
      "timeBase": "1/90000", "channels": 1, "maxFrameRate": "30", "maxBitRate": 5000000,
      "resolutions": [{"width": 1920, "height": 1080}]}]}}
   ```

   Receivers require `index`, `ssrc`, a known `rtpPayloadType`, `timeBase`
   (`1/N`, 16000 ≤ N ≤ 90000), `codecName`, audio `bitRate`, and **both**
   `aesKey` and `aesIvMask` (an unencrypted offer is rejected). Payload types:
   Open Screen defines one per codec (Opus 96, AAC 97, VP8 100, H.264 101, …),
   but its `use_android_rtp_hack`, on by default and left on by Chrome, sends
   **127 for audio and 96 for video** whatever the codec. foxCast does the
   same.
3. The receiver answers `{"type": "ANSWER", "seqNum": 3, "result": "ok",
   "answer": {"udpPort": …, "sendIndexes": [0, 1], "ssrcs": [ …receiver SSRCs ],
   "constraints": {"video": {"maxDimensions": {"width": …, "height": …}}}}}`.
   On failure it sends `"result": "error"` with `error.code` and
   `error.description`. foxCast sizes the capture to `maxDimensions` (at most
   1920×1080).
4. All streams go over **one UDP socket** to the device's address at
   `udpPort`. RTP carries the sender's OFFER SSRC. The receiver sends RTCP
   back to the packets' source address from its ANSWER SSRC, and the sender
   ignores RTCP from anywhere else.
5. Stop as for playback: `STOP` the app's session on the receiver namespace.
   During the session nothing more is sent on the webrtc namespace.

### Frames

Every encoded frame (an H.264 access unit, or one 10 ms Opus packet) gets
the next **frame ID**, starting at 0. A key frame references itself; a delta
frame references the previous ID. Audio frames are all key frames. The RTP
timestamp is in the stream's clock (90 kHz, 48 kHz). foxCast takes it from
the capture time, so audio and video share one timeline. H.264 is Annex B
with SPS/PPS in band ("Cast receivers expect Annex-B bitstreams with in-band
parameter sets", Chromium's `media_video_encoder_wrapper.cc`).

**Encryption:** AES-128-CTR over the whole frame, before packetizing. The
initial counter block is 16 zero bytes with the 32-bit big-endian frame ID
in bytes 8–11, XORed with `aesIvMask`.

**Packets** (at most 1452 bytes, which fits IPv6 over Ethernet; a 0-byte frame
is one packet):

| Bytes | Field |
|-------|-------|
| 0 | `0x80` (RTP v2) |
| 1 | marker (last packet of the frame) \| payload type |
| 2–3 | sequence number (random start, +1 per packet; a retransmission repeats the packet unchanged) |
| 4–7 | RTP timestamp |
| 8–11 | sender SSRC |
| 12 | `0x80` key frame \| `0x40` reference ID present \| extension count (6 bits) |
| 13 | frame ID, low 8 bits |
| 14–15 | packet ID |
| 16–17 | max packet ID (packets − 1) |
| 18 | referenced frame ID, low 8 bits |
| … | extensions: 16-bit `type<<10 \| size`, then data. Type 1 (adaptive latency) is a uint16 playout delay in ms |
| … | encrypted payload |

### RTCP

The sender sends a **Sender Report** (PT 200: SSRC, NTP time, the RTP
timestamp of that instant, packet and payload-octet counts) every 500 ms per
stream. It also sends one **before the first RTP packet**: Open Screen's
receiver drops packet 0 of every frame until it has had a Sender Report.

The receiver sends **Cast feedback** (PT 206, FMT 15): receiver SSRC, sender
SSRC, `CAST`, the 8-bit checkpoint frame ID (every frame up to it is complete),
a count of loss fields, and the playout delay in ms. Each loss field is a
frame ID, a packet ID (`0xffff`: the whole frame), and a bitmap of the 8
packets after it. An optional `CST2` block follows with a counter, a length
and a bit vector of frames received after the gap (bit 0 is checkpoint + 2).
8-bit IDs are widened against the newest frame sent. A receiver's checkpoint
starts at frame −1 (`0xff`). A **PLI** (PT 206, FMT 1) asks for a key frame.

foxCast's sender, after Open Screen's `sender_impl.cc`:

- forgets frames at or before the checkpoint, and those ACKed in `CST2`;
- resends NACKed packets at once, throttling repeats of the same packet to
  one per 20 ms;
- resends the newest frame's last packet when it stays unacknowledged
  ("kickstart"), which draws feedback;
- keeps at most 120 frames unacknowledged. Beyond that it drops frames, and
  for video it then waits for a key frame;
- on PLI, drops delta frames until the encoder's next key frame. The encoder
  makes one every 2 s; foxCast cannot ask it for one sooner;
- ends the session after 15 s without RTCP.

The capture, the source picker, the audio output device ("<device>
(foxCast)"), `-remember-source` and RTMP ingest are those of AirPlay
mirroring. Video is always H.264 (`-video-codec hevc` is refused). Audio is
48 kHz stereo Opus at 128 kbit/s from a separate GStreamer pipeline
(`sender.StartOpusCapture`). Playout delay is `-target-latency-ms`, else
400 ms.

## Tray app

`foxCast gui` browses for `_googlecast._tcp` alongside AirPlay and lists Cast
devices with the same rows and actions:

- Mirror and Play for devices with a screen (capability bit 1, or unknown).
- Play Sound for every device, the only action on speakers.

Cast devices never pair, so their actions are in the tray menu from the
start. Receivers added by address on port 8009 are Cast devices. There is no
PTP line and no "continue in browser" for them.

## Not implemented

- Device authentication (`deviceauth`).
- Opening YouTube and other links in their Cast apps. Each app has its own
  protocol (YouTube's is the "lounge" API), so `play -cast` with such a link
  asks for `-app never` instead.
- Mirroring: VP8/VP9/AV1/HEVC video, AAC audio, remoting, receiver event
  logs, adaptive bitrate (RTT and loss estimates), and forcing an encoder key
  frame on PLI.
- Volume, queues, subtitles tracks (`tracks` in `LOAD`).
- Handing off what a Cast device plays (`handoff`), and opening links in Cast
  apps from the tray.
