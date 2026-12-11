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

## Ports

- `5080/udp` SIP, private `sip` network only (never published).
- `5081` TLS SIP, disabled.
- `8021` Event Socket, bound to `127.0.0.1` inside the container.
- `16384-16484/udp` RTP, published on the host (101 ports ≈ 50 calls).

## Files

`conf/` is mounted read-only at `/etc/freeswitch-tmpl` and copied to
`/etc/freeswitch` at start. `docker-entrypoint.sh` renders `vars.xml`, the
carrier gateway and the carrier dialplan extension from the environment, then
execs the upstream image entrypoint.
