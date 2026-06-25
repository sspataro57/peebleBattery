# build
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY main.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /peeblebattery .

# run
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /peeblebattery /peeblebattery
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/peeblebattery"]
