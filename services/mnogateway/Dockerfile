FROM golang:1.27 AS build
WORKDIR /src
COPY observability/ ./observability/
COPY dbmigrate/ ./dbmigrate/
COPY mnogateway/ ./mnogateway/
RUN cd mnogateway && CGO_ENABLED=0 go build -o /mnogateway .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /mnogateway /mnogateway
EXPOSE 50072
USER nonroot:nonroot
ENTRYPOINT ["/mnogateway"]
