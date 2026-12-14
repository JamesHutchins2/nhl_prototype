FROM golang:1-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /nhl-caller .

FROM gcr.io/distroless/static-debian12
COPY --from=build /nhl-caller /nhl-caller
ENV DATA_DIR=/data PORT=8080
EXPOSE 8080
ENTRYPOINT ["/nhl-caller"]
