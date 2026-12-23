FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /steam_points_shop ./cmd/steam_points_shop && mkdir /data

# No shell, no package manager, runs as user 65532.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /steam_points_shop /steam_points_shop
COPY --from=build --chown=65532:65532 /data /data
# Inside the container the server must listen on every interface;
# compose.yaml publishes the port to this machine only.
ENV LISTEN_ADDR=0.0.0.0:8080 DATA_DIR=/data
VOLUME /data
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/steam_points_shop"]
