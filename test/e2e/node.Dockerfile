# A disposable privileged Docker-in-Docker node for end-to-end tests.
FROM docker:29-dind
RUN apk add --no-cache nftables curl iproute2 git git-daemon openssl ufw
