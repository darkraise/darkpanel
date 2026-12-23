# Headscale

## Overview

[Headscale](https://headscale.net) is an open-source control server for
Tailscale's clients. With a server of your own, your hosts, laptops and phones
form a private network without a Tailscale account. The `headscale` module is
the part of Darkpanel for running such a server in a container on one of your
hosts.

In this version the module has no action. It is on for every host, and it
changes nothing there.

## Before you start

- The host needs Docker. Without it the module is unavailable, and the host's
  card on the Hosts page says why.
- Whoever controls a Headscale server decides which devices are in its network
  and what they reach there. Everything the module does is for admins only.
