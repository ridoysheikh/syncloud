# A recursive resolver for the global DNS test (Phase 30e): what a visitor's
# provider runs between the browser and SynCloud's name servers.
FROM alpine:3.22
RUN apk add --no-cache unbound
