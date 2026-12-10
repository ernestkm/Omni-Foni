FROM golang:1.27 AS build
WORKDIR /src
COPY observability/ /src/observability/
COPY dbmigrate/ /src/dbmigrate/
COPY retention/ /src/retention/
COPY notifications/ /src/notifications/
WORKDIR /src/notifications
RUN CGO_ENABLED=0 go build -trimpath -o /out/notifications .

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/notifications /app/notifications
USER nonroot:nonroot
ENTRYPOINT ["/app/notifications"]
