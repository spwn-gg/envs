# spwn

spwn is an environment engine for coding agents. It lets an agent fork its whole running world (services,
databases, files, and the ports and URL bound to them) in seconds, mid-task, and reset it when it breaks
something. The world is defined in a committed `spwn.yaml` and driven by the agent over MCP.

- Website and docs: <https://env.spwn.gg>
- What we are building: [`product_requirements/`](product_requirements/README.md)
- How it is built: [`design/001-architecture.md`](design/001-architecture.md)
- Contributor conventions: [`CLAUDE.md`](CLAUDE.md)

## Install

```sh
go install github.com/spwn-gg/envs/cmd/spwn@latest
```

## License

spwn, the engine in this repository, is open source under the [Apache License 2.0](LICENSE). Use it, modify it
and ship it, commercially or not, under the terms of that license. The team server that the `remote` mapping
in `spwn.yaml` points to is a separate, commercial product and is not in this repository.
