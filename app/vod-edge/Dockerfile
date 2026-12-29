FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY app/vod-edge/*.go ./app/vod-edge/
COPY app/vod-edge/vod-fallback.js ./app/vod-edge/
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -o /vod-edge ./app/vod-edge

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /vod-edge /vod-edge
USER 65532:65532
EXPOSE 8443/tcp 8443/udp
ENTRYPOINT ["/vod-edge"]
CMD ["-listen", ":8443", "-origin", "http://portal:80", "-cert", "/tls/cert.pem", "-key", "/tls/key.pem"]
