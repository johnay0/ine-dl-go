# Build a static binary.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=docker
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/ine-dl .

# Small runtime image. Mount a directory holding config.json on /data:
#   docker run --rm -it -v "$PWD:/data" ine-dl -lcc
FROM alpine:3
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/ine-dl /usr/local/bin/ine-dl
WORKDIR /data
ENTRYPOINT ["ine-dl"]
