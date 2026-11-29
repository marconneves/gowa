# Calls

GOWA records incoming calls and can reject them (always available), and, as an **experimental** feature of this fork,
places live WhatsApp voice and video calls whose audio and video run in a browser.

> **Read this first.** Live calls use [meowcaller](https://github.com/purpshell/meowcaller), an unofficial
> re-implementation of WhatsApp's VoIP stack on top of whatsmeow. WhatsApp can change the protocol at any time and
> break it without notice, and a calling pattern that does not look like a person (many outgoing calls, calls to
> numbers without a conversation, a freshly paired number) is a strong ban signal. Use a number you can lose, keep
> call volume human, and tell the other party when the call is recorded.

## What works

| | Without `WHATSAPP_CALL_AUDIO` | With `WHATSAPP_CALL_AUDIO=true` |
|---|---|---|
| Incoming call webhook (`call.offer`) and rejection (`POST /call/reject`, `WHATSAPP_AUTO_REJECT_CALL`) | ✅ | ✅ |
| Call history (`GET /call/logs`, chat rows with `media_type: "call"`) | incoming | incoming + outgoing |
| Place a 1:1 voice or video call | ❌ | ✅ (`POST /call/start`) |
| Talk through a browser (microphone, speaker, camera) | ❌ | ✅ (WebRTC, `POST /call/{id}/media`) |
| State webhook with duration and result (`call.state`) | ❌ | ✅ |
| Recording (stereo WAV, both sides) | ❌ | ✅ (`GET /call/{id}/recording`) |
| Answer or decline incoming 1:1 calls from a browser | ❌ | ✅ (`POST /call/{id}/answer`, `POST /call/{id}/reject`) |
| Group calls | ❌ | ❌ (not exposed) |

## How it works

```mermaid
sequenceDiagram
  participant B as Browser (operator)
  participant G as GOWA
  participant W as WhatsApp relay
  participant P as Contact's phone
  B->>G: POST /call/start {phone, video}
  G->>W: call offer (meowcaller over whatsmeow)
  W->>P: rings
  B->>G: POST /call/{id}/media {SDP offer}
  G-->>B: SDP answer (WebRTC: G.722 audio, H.264 video)
  P-->>W: accept
  B-)G: mic (G.722) / camera (H.264)
  G-)W: MLow audio (16 kHz) / H.264 over SRTP
  W-)G: contact's audio / video
  G-)B: G.722 / H.264
  G->>G: stereo WAV (left = operator, right = contact)
```

- **Signaling** goes through raw `<call>` stanzas sent with whatsmeow's `DangerousInternals`. meowcaller patches the
  client's unexported node handler map to receive `<ack class="call">` (where the relay allocation arrives). That is
  why the call client must be attached **before** the device connects, and why `WHATSAPP_CALL_AUDIO` needs a restart.
- **Audio** to WhatsApp is MLow, Meta's 16 kHz codec, implemented in pure Go by meowcaller. GOWA converts it to PCM and
  bridges it to the browser as G.722 (wideband, pure Go, supported by every browser). Opus on WhatsApp's side is not
  implemented by the library yet.
- **Video** is H.264 end to end: GOWA depacketizes the browser's RTP into Annex-B access units for WhatsApp and the other
  way round, without transcoding. When WhatsApp asks for a keyframe, GOWA asks the browser (PLI).
- **One live call per device.** A second `POST /call/start` answers `409 DEVICE_BUSY`; an incoming call that arrives
  during another call is left to the phone (still reported by `call.offer`).
- An outgoing call nobody answers ends after **60 s** (`no_answer`).

### Incoming calls

With `WHATSAPP_CALL_AUDIO` on, every incoming 1:1 call becomes a live call: `call.state` with `direction: incoming`,
`state: ringing`, `from` (digits) and `from_lid`. Connect a browser with `POST /call/{id}/media` (before or after
answering), then `POST /call/{id}/answer`, or decline with `POST /call/{id}/reject`. GOWA never declines on its own:
a call nobody answers ends as `missed` (when the caller gives up, or after 60 s of ringing on our side) while the phone
keeps ringing on the account's other devices. `WHATSAPP_AUTO_REJECT_CALL=true` keeps priority and rejects first.
`call.offer` is still sent for every incoming call.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `WHATSAPP_CALL_AUDIO` | `false` | Enable live calls (attaches meowcaller to every device; restart required) |
| `WHATSAPP_CALL_AUDIO_ICE_IPS` | empty | IPs announced to browsers as WebRTC host candidates (a LAN/VPN address that is not a local interface) |
| `WHATSAPP_CALL_AUDIO_ICE_PORT` | `0` | Serve all browser media on this one UDP **and** TCP port (open/forward it). `0` = random UDP ports |
| `APP_TLS_CERT_FILE` / `APP_TLS_KEY_FILE` | empty | Serve HTTPS directly. Browsers only allow the microphone and camera on `https://` or `localhost` |
| `WHATSAPP_CALL_ICE_SERVERS` | empty | Fallback STUN/TURN servers (JSON array of `RTCIceServer`) for GOWA's side when `POST /call/{id}/media` sends no `ice_servers`. Meant for local tests: in production the client sends short-lived credentials per call |
| `WHATSAPP_CALL_ICE_TRANSPORT_POLICY` | `all` | Policy for that fallback: `all` or `relay` |

The WhatsApp leg needs outbound UDP to Meta's relays (port 3478). The browser leg needs a path between the browser and
GOWA's media:

- **Same machine:** nothing to configure.
- **LAN/VPN:** set `WHATSAPP_CALL_AUDIO_ICE_IPS` and `WHATSAPP_CALL_AUDIO_ICE_PORT` and let the browser reach that port.
- **No inbound port at all** (GOWA behind an HTTP-only tunnel such as Cloudflare Tunnel, a router you cannot open):
  use a **TURN relay**. Both the browser and GOWA open only *outbound* connections to the TURN server, which
  forwards the media. See [TURN relay](#turn-relay).

### TURN relay

Send `ice_servers` (and usually `ice_transport_policy: "relay"`) with `POST /call/{id}/media`. They configure
**GOWA's** side; the browser uses its own `RTCPeerConnection({ iceServers, iceTransportPolicy })`. Issue separate
short-lived credentials for each side (Cloudflare Realtime TURN and coturn's `use-auth-secret` both mint them from a
key, valid for a few hours).

```json
POST /call/{call_id}/media
{
  "sdp": "<browser offer, ICE gathered>",
  "ice_transport_policy": "relay",
  "ice_servers": [{
    "urls": ["turn:turn.cloudflare.com:3478?transport=udp",
             "turn:turn.cloudflare.com:3478?transport=tcp",
             "turns:turn.cloudflare.com:5349?transport=tcp"],
    "username": "<short-lived username>",
    "credential": "<short-lived credential>"
  }]
}
```

- `urls` is a string or an array. `turn:` over UDP or TCP and `turns:` (TLS over TCP, ports 443/5349) all work;
  list several so restrictive networks can fall back to TCP/TLS. A `turns:` certificate must be valid for the host.
- `ice_transport_policy`: `all` (default: host, STUN and relay candidates) or `relay` (only the TURN relay; the
  answer carries no internal IPs). `relay` needs at least one `turn:`/`turns:` server.
- **Credentials are never logged, stored or returned**: not in webhooks, `GET /call/{id}` or error messages. Logs
  show only the URLs.
- Works for outgoing and incoming calls: `/media` can come before or after `/answer`.
- Without `ice_servers` the request behaves as before (host candidates, `WHATSAPP_CALL_AUDIO_ICE_*`), falling back
  to `WHATSAPP_CALL_ICE_SERVERS` if set.
- Errors: `400 ICE_CONFIG_INVALID` (bad URL scheme, TURN without credential, unknown policy, `relay` without TURN);
  `502 ICE_RELAY_UNAVAILABLE` when `relay` was requested but GOWA could not allocate a relay (TURN unreachable,
  credential wrong or expired).
- `GET /call/{id}` `stats.media_candidate_local` / `media_candidate_remote` show the selected path once connected:
  `relay` means the media is going through the TURN server.
- Cost/latency: every packet makes a round trip through the TURN server (~100 kbps per direction per call with
  G.722 audio; video adds a few hundred kbps). Prefer a TURN region close to both sides.

`/app/info` reports `live_calls: true` when the feature is on, so dashboards show call controls only then.

## REST

All routes are device scoped (`X-Device-Id`).

| Route | |
|---|---|
| `POST /call/start` `{"phone": "628…", "video": false}` | Place a call; returns the call (`state: calling`) |
| `GET /call/active` | The device's live call, or `null` |
| `GET /call/{call_id}` | Live state with media stats, or the stored record of an ended call (survives restarts) |
| `POST /call/{call_id}/media` `{"sdp": "<offer>", "ice_servers"?: […], "ice_transport_policy"?: "all"\|"relay"}` | Connect a browser; returns `{"type":"answer","sdp":…}`. Gather ICE first (no trickle). A new offer replaces the previous browser. Optional TURN: see [TURN relay](#turn-relay) |
| `POST /call/{call_id}/video` `{"enabled": true}` | Camera on/off; on a voice call, asks the contact to switch to video |
| `POST /call/{call_id}/answer` | Answer a ringing incoming call |
| `POST /call/{call_id}/reject` | Decline a ringing incoming call |
| `POST /call/{call_id}/end` | Hang up |
| `GET /call/{call_id}/recording[?channels=mono]` | WAV after the call ends |
| `GET /call/logs` | Incoming and outgoing calls, newest first |
| `POST /call/reject` | Reject an incoming call |

Browser side, in short:

```js
const mic = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true } })
const pc = new RTCPeerConnection()
mic.getTracks().forEach((t) => pc.addTrack(t, mic))
pc.addTransceiver('video', { direction: 'sendrecv' }) // camera can be turned on later
pc.ontrack = (e) => { /* play e.streams / e.track */ }
await pc.setLocalDescription(await pc.createOffer())
await new Promise((r) => (pc.onicegatheringstatechange = () => pc.iceGatheringState === 'complete' && r()))
const { results } = await post(`/call/${id}/media`, { sdp: pc.localDescription.sdp })
await pc.setRemoteDescription(results)
```

Errors: `501 CALL_DISABLED`, `503 DEVICE_NOT_READY`, `409 DEVICE_BUSY`, `404 CALL_NOT_FOUND`, `409 CALL_STATE_CONFLICT`
(also answering an outgoing or already answered call), and on `/media` `400 ICE_CONFIG_INVALID` /
`502 ICE_RELAY_UNAVAILABLE`.

With a TURN relay, give the browser its own credentials and the same policy:

```js
const pc = new RTCPeerConnection({ iceServers: browserTurn, iceTransportPolicy: 'relay' })
// … same as above, then:
await post(`/call/${id}/media`, { sdp: pc.localDescription.sdp, ice_servers: gowaTurn, ice_transport_policy: 'relay' })
```

## Webhook

`call.state`, one event per state (`calling`, `ringing`, `accepted`, `active`, `rejected`, `ended`) with `direction`,
`to` (outgoing) or `from`/`from_lid` (incoming) as digits, `duration_sec`, `ring_sec`, `reason` and
`recording_available`. See [webhook payload](./webhook-payload.md#live-call-state-callstate).
Devices with a webhook event filter must include `call.state`.

## Recording

`storages/calls/<call_id>.wav`: 16 kHz, 16-bit PCM, **stereo**: left is exactly what the operator sent, right is the
contact as decoded from WhatsApp, so transcription can separate speakers. `?channels=mono` mixes both. About 3.8 MB per
minute; convert to Opus for archiving if needed. Recording starts when the call is placed, so the operator's channel
includes what was said while it rang. Recording a call without telling the other party may be unlawful where you are.

## MCP

`whatsapp_call` with `action`: `logs`, `reject` (by `call_id` for a live ringing call), `start`, `answer`, `active`,
`get`, `end`, `recording`. A call started over
MCP rings with silence until someone joins it from a browser (the dashboard shows **Join with this browser**).

## Dashboard

The upstream dashboard (`aldinokemal/gowa-ui`, the default `APP_UI_REPO`) has no call controls. This fork's call UI
lives in an **internal, unlicensed fork** of it (`marconneves/gowa-ui`, branch `feat/calls`): a call button in the chat
header and the Messaging recipient bar, a floating call panel (mute, camera, hang up, duration, stats, video), call
rows in chat history and a Calls tab with history and recordings. It is **for local testing only**: it is never the
default and never goes into the image. `scripts/poc-lan.sh` serves a local build of it with `APP_UI_CACHE_DIR` and
`APP_UI_AUTO_UPDATE=false`.

## Testing on a LAN

```sh
scripts/poc-lan.sh   # HTTPS + Basic Auth, ICE on 10.1.0.1:3998, local dashboard build if present
```

It reads the Basic Auth line from `~/.cache/crm-analise/poc-cred.txt` and the TLS pair from
`~/.cache/crm-analise/poc-tls/` (generated if missing); nothing secret lives in the repository.

## Capacity

Measured on a 2016 Xeon (E5-2680 v4): the MLow encoder takes about 8.6 ms per 60 ms frame (≈14 % of a core per call);
decoding and G.722 are negligible. Plan for about 6 simultaneous calls per core. Bandwidth is about 20 kbit/s per
direction on the WhatsApp side and 80 kbit/s per direction on the browser side (G.722), plus video when used.

## Versions

meowcaller is pinned at `27a3c6b`, the last commit built on upstream `go.mau.fi/whatsmeow`; later commits switched to
a whatsmeow fork. Every whatsmeow upgrade in GOWA must re-test calls: meowcaller depends on whatsmeow's unexported
`nodeHandlers` field and fails with "upstream whatsmeow node handler layout changed" if it moves.
