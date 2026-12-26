# runner-fleet

Autoscaler for self-hosted GitHub Actions runners: cloud VMs on demand, several jobs per VM, scale to zero.

**Not yet tried with real VMs.** The first version is complete and tested against a pretended GitHub and a pretended Google Cloud. It
serves several private repositories of a personal account, which share the VMs and the limits.

- [Setting up a fleet](docs/setup.md), and what is missing
- [Watching it](docs/watching.md): status page, metrics, MCP server
- [Variants](docs/variants.md): a cheap fleet and a fast one, and a switch between them
- [Trying settings before they cost anything](docs/simulate.md)
- [Design](docs/design.md)
- [Every setting](config.example.yaml)

License: [Apache-2.0](LICENSE).
