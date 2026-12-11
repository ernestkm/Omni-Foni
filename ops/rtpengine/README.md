# rtpengine media relay

rtpengine sits beside Kamailio and rewrites the SDP of every authorised call so
the RTP/RTCP streams terminate on the relay instead of being exchanged
directly between endpoints. That gives media NAT traversal and SDP topology
hiding (endpoints never learn each other's media address). It does not proxy
SIP: Kamailio stays the only signalling path.

## How Kamailio drives it

| Point | Call | Why |
| --- | --- | --- |
| `EDGE_REPLY` (allowed INVITE) | `rtpengine_offer()` | Only authorised calls allocate media. This route runs after `t_continue()`, whose context reads as a failure route, so `manage()` would delete instead of offer. A relay failure answers `503`. |
| `onreply_route` | `rtpengine_manage()` | Answers 1xx/2xx SDP (including a late offer in the 200) and deletes on final failures. An answer that cannot be rewritten is dropped rather than leaking media around the relay. |
| `WITHINDLG` | `rtpengine_manage()` | ACK answers, BYE deletes, a re-INVITE offers again. |
| `CANCEL`, `EDGE_FAILURE` | `rtpengine_delete()` | Teardown never depends on the relay being reachable. |

The offer flags are `replace-origin replace-session-connection ICE=remove`:
origin and connection lines are rewritten to the relay and ICE candidates are
stripped so an endpoint cannot pick a direct path.

## Media HA

Two relay instances run (`rtpengine` and `rtpengine-2`) and Kamailio lists both
in `rtpengine_sock` with equal weight. The module balances new calls across
them and disables a node that stops answering (`rtpengine_disable_tout`,
default 60 s, then it is retried; aggressive redetection pings all nodes when
none answers). Offer, answer and delete for one call stay on the same node.

Scope: this is process/container HA on a single host. It keeps new calls
working when one relay dies. Media of an in-progress call does not migrate -
endpoints hold the dead relay's ports - and the host or FreeSWITCH (the B2BUA)
dying still takes calls down.

## Session behaviour and failure boundaries

One call's offer, answer and delete are pinned to one relay: Kamailio's
`rtpengine_sock` selection happens at offer time and the module remembers the
node for the call id. The boundaries that follow from that:

| Failure | Effect |
| --- | --- |
| One relay process dies | New calls land on the surviving relay after `rtpengine_disable_tout` (60 s); in-progress calls on the dead node lose media because endpoints hold its ports. |
| Kamailio dies | Existing media keeps flowing (the relay forwards independently), but nothing can tear it down; streams are reclaimed after `RTPENGINE_TIMEOUT` of silence. |
| The host dies | Everything is down; this is single-host HA only. |
| Signaling lost mid-call | No `rtpengine_delete` arrives; the `--timeout` backstop frees the ports. |
| Offer relayed, call cancelled | `CANCEL`/failure routes call `rtpengine_delete`, so ports are freed immediately. |

The timeout is set from `RTPENGINE_TIMEOUT` (default 60 s) and validated at
start. To verify a relay is answering, check its logs for ng-protocol commands
while placing a call (`docker logs -f omni-fon-rtpengine-1`), or list its media
ports with `ss -lun` inside the container.

## Interfaces and ports

- `22222/udp` ng control protocol, `sip` network only (Kamailio dials both
  relays, rendered into the config from `RTPENGINE_SOCK`).
- Relay 1 `30000-30100/udp` and relay 2 `30101-30201/udp` media, published on
  the host in production. 101 ports is roughly 50 calls with RTP+RTCP on two
  legs; widen the ranges (and the firewall) to scale.

The daemon forwards in userspace (`--table=-1`): the kernel module cannot load
in a container. The local address is the container's `eth0`; when
`RTPENGINE_EXTERNAL_IP` is set it is advertised in SDP instead of the container
address (production: the host's public IPv4).

## Environment

| Variable | Default | Meaning |
| --- | --- | --- |
| `RTPENGINE_EXTERNAL_IP` | empty | Address advertised in SDP; empty uses the container address |
| `RTPENGINE_PORT_MIN` / `_MAX` | `30000` / `30100` | Relay 1 media range |
| `RTPENGINE2_PORT_MIN` / `_MAX` | `30101` / `30201` | Relay 2 media range |
| `RTPENGINE_LOG_LEVEL` | `6` | 0-7, 6 info, 7 debug |
| `RTPENGINE_TIMEOUT` | `60` | Seconds of silence before a media stream's ports are reclaimed (the backstop when signalling is lost) |

## Image

`Dockerfile` is a thin `debian:bookworm-slim` layer over the Debian
`rtpengine-daemon` package (GPL-3.0, separate binary, no linkage with the Go
services) and runs as an unprivileged system user.
