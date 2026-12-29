# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/ web/
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/lectures ./cmd/lectures

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends bash ca-certificates curl ffmpeg \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --uid 1000 lectures \
    && mkdir /data && chown lectures:lectures /data

USER lectures
WORKDIR /home/lectures
# The claude CLI writes the lectures. It signs in with CLAUDE_CODE_OAUTH_TOKEN.
RUN curl -fsSL https://claude.ai/install.sh | bash
ENV PATH=/home/lectures/.local/bin:$PATH \
    DISABLE_AUTOUPDATER=1 \
    LECTURES_DATA=/data

COPY --from=build /out/lectures /usr/local/bin/lectures
VOLUME /data
EXPOSE 8484
ENTRYPOINT ["lectures"]
CMD ["serve", "-addr", "0.0.0.0:8484"]
