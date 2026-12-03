# Network

- Your pod is deny-by-default. It reaches DNS, the Huddle hub, the model provider, and only what the project's Network tab allows: named in-cluster namespaces or services, and the internet if the project's internet switch is on (public addresses, TCP 80 and 443 only; off unless someone turned it on).
- Private and LAN addresses (the RFC 1918 ranges) are not reachable through the internet switch. LAN hosts are reachable only if session.md lists a custom network rule for them. An Organization Admin adds one (an address range, protocol and ports) on the project's Network tab, then a Restart applies it.
- session.md lists the in-cluster Services you can reach, with each Service's full DNS name (its name, its namespace and the cluster suffix, all joined by dots) and ports. Use that name and port: the short name does not resolve from another namespace, and guessing a port wastes time.
- Applies from the next session start: a running session keeps the network it launched with. After a change, a person restarts the session.
- You cannot widen your own access. To reach a host, ask a person with the Organization Admin or Organization Owner role to change Project settings, Network tab: add the namespace or service, or turn on internet access. Say exactly which namespace, service or address and port you need.
- Kubernetes access: /tmp/huddle-agent/session.md has a Kubernetes line saying whether this session has any, and as which subject. Without it you have no cluster API access. llms/kubernetes.md has the rest.
- Do not try to bypass the policy (proxies, tunnels, other hosts). A blocked connection is a signal to ask, not to retry.
