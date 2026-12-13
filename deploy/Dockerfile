# memport-web as a tiny container: one static binary on scratch, run as
# a non-root uid. Built by deploy/build-image.sh, which prepares the
# context (the binary plus an empty data/ dir owned by that uid), so
# no base image has to be pulled.
FROM scratch
COPY --chown=65532:65532 data/ /data/
# hosted mode: accounts and per-account memory, and backup snapshots
# (empty dirs, so fresh named volumes mounted here belong to 65532)
COPY --chown=65532:65532 data/ /hosted/
COPY --chown=65532:65532 data/ /backup/
COPY memport-web /memport-web
# root certificates, for outgoing HTTPS (Google sign-in)
COPY ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
USER 65532:65532
ENV MEMPORT_HOME=/data
VOLUME /data
EXPOSE 7417
# 0.0.0.0 inside the container is only reachable on the compose
# network; memport-web refuses this without MEMPORT_WEB_PASSWORD_HASH.
ENTRYPOINT ["/memport-web", "--addr", "0.0.0.0:7417", "--trust-proxy"]
