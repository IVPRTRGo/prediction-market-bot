FROM golang:1.25 AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /pmbot ./cmd/pmbot

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /pmbot /pmbot
EXPOSE 8090
ENTRYPOINT ["/pmbot", "-feed", "polymarket", "-addr", ":8090"]
