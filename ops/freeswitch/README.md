# FreeSWITCH media server

FreeSWITCH is the media/B2BUA hop behind Kamailio. It does **not** own rates or
routes: `catalogue` rates calls and `routing` resolves the trunk, and
`switching` charges them. Kamailio only relays a call here after the
switching → routing/LCR → SBC → OCS chain has authorised it.

## How a call reaches FreeSWITCH

1. A carrier/trunk row in `routing` gets `target_uri = sip:freeswitch:5080`.
2. `ResolveLcr` returns that trunk for the dialled number.
3. sipedge returns `max_seconds|sip:freeswitch:5080` to Kamailio.
4. Kamailio relays the INVITE to FreeSWITCH on the private `sip` network.
5. FreeSWITCH's `public` dialplan bridges the numeric destination to the
   `carrier` gateway (`sofia/gateway/carrier/<number>`).
6. RTP is anchored on FreeSWITCH, which is why the RTP range is published on
   the host.

Without `FREESWITCH_CARRIER_HOST` the gateway is not created and the dialplan
answers `404 No Route`, so a misconfigured trunk fails closed.

## Environment

| Variable | Default | Meaning |
| --- | --- | --- |
| `FREESWITCH_DOMAIN` | `ofcf.hostedservices.cloud` | SIP domain / directory domain |
| `FREESWITCH_DEFAULT_PASSWORD` | `change-me` | Directory password (inbound auth is off) |
| `FREESWITCH_ESL_PASSWORD` | `ClueCon` | Event Socket password, loopback only |
| `FREESWITCH_EXTERNAL_IP` | `auto` | IP advertised in SDP. Set the host public IP in production |
| `FREESWITCH_CARRIER_HOST` | empty | Carrier SIP host/port (`sip.example.net:5060`) |
| `FREESWITCH_CARRIER_REALM` | carrier host | SIP realm |
| `FREESWITCH_CARRIER_USERNAME` | empty | Gateway username / from-user |
| `FREESWITCH_CARRIER_PASSWORD` | empty | Gateway password |
| `FREESWITCH_CARRIER_FROM_DOMAIN` | realm | From domain |
| `FREESWITCH_CARRIER_REGISTER` | `false` | Register the gateway with the carrier |
| `FREESWITCH_CODECS` | `PCMU,PCMA,G722,OPUS` | Codec preference list for both directions; unknown codecs fail the boot |
| `FREESWITCH_CARRIER_CODECS` | empty (inherit) | Codec list forced on the carrier bridge via `absolute_codec_string` |
| `FREESWITCH_MAX_SESSIONS` | `100` | Switch-core session cap, rendered into `switch.conf.xml`; defaults to the published RTP capacity |
| `FREESWITCH_SESSIONS_PER_SECOND` | `30` | Call-setup admission rate, rendered into `switch.conf.xml` |

## Ports

- `5080/udp` SIP, private `sip` network only (never published).
- `5081` TLS SIP, disabled.
- `8021` Event Socket, bound to `127.0.0.1` inside the container.
- `16384-16484/udp` RTP, published on the host. A bridged call holds one
  RTP and one RTCP port on each of its two legs, so 101 ports is about 25
  concurrent bridged calls (the `FREESWITCH_MAX_SESSIONS=100` default is two
  SIP sessions per call).

## Capacity and transcoding policy

Three numbers bound media, and they must move together:

| Knob | Default | Bounds |
| --- | --- | --- |
| RTP port range (`16384-16484/udp`) | 101 ports | ~25 bridged calls (4 ports each) |
| `FREESWITCH_MAX_SESSIONS` | 100 | SIP sessions, 2 per bridged call |
| `FREESWITCH_SESSIONS_PER_SECOND` | 30 | New sessions admitted per second |

Raising the session cap without widening the RTP range only moves the failure
from a clean SIP rejection to calls with no media ports. Widen the published
range (compose `ports`, host firewall, cloud security group) first, then raise
`FREESWITCH_MAX_SESSIONS` to twice the new call capacity.

Transcoding is the CPU hot spot: when the two legs negotiate different codecs,
FreeSWITCH decodes and re-encodes every packet. The policy is:

- Keep G.711 (PCMU/PCMA) as the common denominator end to end; it is the
  cheapest path and needs no DSP.
- Put only codecs the carrier actually offers in `FREESWITCH_CARRIER_CODECS`,
  and keep it a subset of `FREESWITCH_CODECS`. A carrier list that forces
  G.729/AMR/OPUS-to-G.711 conversion on every call limits the box far below the
  port-derived capacity.
- G722 is narrow-band-signalling wideband codec; bridging G722 to G711 still
  transcodes. Prefer matching the endpoints' negotiated codec when possible.
- The codec lists are validated at boot; an unknown name fails the container
  instead of silently negotiating something unintended.

## Files

`conf/` is mounted read-only at `/etc/freeswitch-tmpl` and copied to
`/etc/freeswitch` at start. `docker-entrypoint.sh` renders `vars.xml`, the
carrier gateway and the carrier dialplan extension from the environment, then
execs the upstream image entrypoint.
