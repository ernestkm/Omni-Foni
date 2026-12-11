# Media relay for the SIP edge. rtpengine is Debian-packaged (GPL-3.0), so the
# image stays a thin bookworm-slim layer over the distro binary instead of
# trusting a third-party image. Kernel forwarding is unavailable in a
# container; the daemon runs in userspace (see docker-entrypoint.sh).
FROM debian:bookworm-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends rtpengine-daemon \
 && rm -rf /var/lib/apt/lists/*

COPY docker-entrypoint.sh /docker-entrypoint.sh
RUN chmod +x /docker-entrypoint.sh

USER rtpengine
ENTRYPOINT ["/docker-entrypoint.sh"]
