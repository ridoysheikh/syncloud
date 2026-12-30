# Global DNS

Send each visitor to the nearest region, and away from one that is down. You hand SynCloud **one subdomain**, such as `lb.example.com`; your load balancer servers answer for it themselves, so it keeps working while the controller is down. The rest of your domain, and your mail, stay where they are.

You need:

- servers in two places or more, with [regions](../operations/nodes-and-pools.md) set;
- load balancers there that answer on port 443;
- two servers with a public IPv4 address to be name servers (any server; load balancers in different places are suggested);
- **UDP and TCP port 53** open to those servers from anywhere, also in your cloud provider's firewall. SynCloud opens it in its own.

## Turn it on

**Domains → Global DNS**, or:

```sh
synctl global-dns set lb.example.com --name-server fsn-1 --name-server sin-1
synctl global-dns show      # the records to create
synctl global-dns check     # asks public resolvers whether it works
```

Then create the records it shows where `example.com` is hosted: an `NS` record for `lb.example.com` for each name server, and an `A` record for each of their names (`lb-ns1.example.com` and so on). With a [DNS provider connected](domains-dns-certificates.md#connect-a-provider) for the domain, `--create-records` (or **Create them at the provider**) does it for you.

## Point your names at it

| Name | Answers with |
| --- | --- |
| `lb.example.com` | the default load balancers |
| `shop.lb.example.com` | the load balancers of project `shop` |

Point an app's name at one of them with a `CNAME`, once:

```
app.example.com.  CNAME  shop.lb.example.com.
```

Then add `app.example.com` to the service as usual.

A **bare domain** (`example.com` without `www`) cannot be a `CNAME`. Either use your DNS host's `ALIAS` or CNAME flattening record with the same target, or keep `A` records that [follow the load balancers](domains-dns-certificates.md); those remove a dead one but do not choose the nearest region, and flattening may not either.

With **Cloudflare's proxy** (the orange cloud) on a record, visitors already reach a nearby Cloudflare location, and Cloudflare chooses the origin. Choosing the nearest origin behind it is Cloudflare's paid Load Balancing.

## Which region a visitor gets

1. **Where they are.** The visitor's network, or their resolver when it does not send one (Cloudflare's 1.1.1.1 never does), is looked up in the free [DB-IP Lite](https://db-ip.com) database. The controller downloads it once a month (about 85 MB) and sends a small table to the name servers. No visitor's address leaves your servers.
2. **How long the trip really takes.** Load balancers read the round-trip times of their visitors' connections, keep only a median per network (`/24`, or `/48` for IPv6), and once two regions have 20 connections from a network within a day, the faster one wins. About 2% of answers name the second-best region so the comparison stays current.
3. If the second region is less than 30 ms slower, both addresses are given.
4. A visitor nothing is known about gets the project's home region.

## When a server dies

Each name server tests every load balancer itself, every 3 seconds. After three failures an address leaves the answers; it returns after answering for 30 seconds. Answers are cached for 30 seconds, so a new visitor moves in about 40 seconds, and one who was given two addresses moves at once. This needs no controller.

If no load balancer looks healthy, all of them are named: a wrong test must not take your site offline. A name server that cannot reach anything changes nothing, since the fault is probably its own.

## Certificates

The challenge names for certificates move under the subdomain (`acme.lb.example.com`), so they no longer depend on the controller's address. `CNAME` records you made earlier for the `sslip.io` name keep working. A domain's **Challenge** tab offers to change them.

## Turn it off

**Domains → Global DNS → Turn off**, or `synctl global-dns off`. Names under the subdomain stop answering at once, so point your `CNAME`s elsewhere first, then delete the `NS` and `A` records.

## Limits

- **DNS caches.** Resolvers are asked to keep an answer for 30 seconds; some keep it longer.
- **One name server is a single point of failure.** Use two in different places; the page warns otherwise.
- **IPv4 only.** Load balancers are named by their public IPv4 address. An IPv6 query gets an empty answer.
- **Changes need the controller.** While it is down the name servers keep answering with what they last received.
- **Only this subdomain.** SynCloud's name servers refuse everything else and never resolve names for others.
