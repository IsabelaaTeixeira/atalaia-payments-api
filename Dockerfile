FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /payments-api ./cmd/payments-api

# No shell and no package manager. Runs as user 65532.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /payments-api /payments-api
EXPOSE 8080 8081
ENTRYPOINT ["/payments-api"]
