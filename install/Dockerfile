# The hub in a container. Build it in a folder that holds the Linux program from a release.
FROM alpine:3.22 AS files
RUN mkdir -p /data /tmp/empty && chown 65532:65532 /data

FROM scratch
COPY --from=files /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=files --chown=65532:65532 /data /data
COPY --from=files --chown=65532:65532 /tmp/empty /tmp
COPY gatehouse /gatehouse
USER 65532:65532
ENV GATEHOUSE_HOME=/data
VOLUME /data
EXPOSE 4717
ENTRYPOINT ["/gatehouse"]
CMD ["serve", "--help"]
