FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/migrato ./cmd/migrato

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/migrato /usr/local/bin/migrato
USER nonroot:nonroot
WORKDIR /migrations
EXPOSE 8754
ENTRYPOINT ["/usr/local/bin/migrato"]
CMD ["serve", "-demo", "-addr", "0.0.0.0:8754", "-listen-any", "-token", "demo"]
