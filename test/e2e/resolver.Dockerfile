# A recursive resolver for the global DNS test.
FROM alpine:3.22
RUN apk add --no-cache unbound
