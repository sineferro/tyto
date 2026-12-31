# Test in a GitHub workflow

tyto is an action for GitHub's workflows too. One step starts a simulated machine, the steps after it test against its BMC, and
the end of the job takes it away. It needs a runner with Linux on amd64 or arm64, and there `git` and `curl`, which GitHub's own
runners have. It needs no container engine, no token and no permission.

```yaml
name: test against a BMC
on: [push, pull_request]
permissions:
  contents: read
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: sineferro/tyto@vX.Y.Z # a release
        id: bmc
      - name: the machine is on
        env:
          BMC: ${{ steps.bmc.outputs.redfish }}
          LOGIN: ${{ steps.bmc.outputs.username }}:${{ steps.bmc.outputs.password }}
        run: |
          curl -sSkf -u "$LOGIN" "$BMC/redfish/v1/Systems/1" | jq -e '.PowerState == "On"'
      - name: its power button is held, and it is off
        env:
          ACT: ${{ steps.bmc.outputs.act }}
          BMC: ${{ steps.bmc.outputs.redfish }}
          LOGIN: ${{ steps.bmc.outputs.username }}:${{ steps.bmc.outputs.password }}
        run: |
          "$ACT" machine/button-hold '{"computer":"host"}'
          "$ACT" clock/advance '{"by":"10s"}'
          curl -sSkf -u "$LOGIN" "$BMC/redfish/v1/Systems/1" | jq -e '.PowerState == "Off"'
```

Put a [release](https://github.com/sineferro/tyto/releases) in the place of `vX.Y.Z`, and your own test in the place of `curl`.
The BMC signed its certificate itself, so a client has to accept that, as `curl -k` does.

## The machine

Without any input it is `boot` of tyto's own test roost, `testing/roost`, which is invented. `platform` names another machine of
a roost, a directory of its `platforms/`, and `roost` a roost of your own, which your repository may hold:

```yaml
      - uses: actions/checkout@v7
      - uses: sineferro/tyto@vX.Y.Z
        id: bmc
        with:
          roost: test/roost
          platform: my-server
          args: |
            --bundle=b1
            --seed=01
```

| Input | Holds | Without it |
|---|---|---|
| `roost` | The directory of a roost. A relative path begins at the workspace | tyto's test roost |
| `platform` | The machine, a directory of the roost's `platforms/` | `boot`. With a `roost` of yours name one, or have `args` say what to serve, as `--scenario=NAME` |
| `username`, `password` | The login of the BMC, an Administrator | `admin`, and a password that is new in each run |
| `redfish-port`, `ipmi-port` | The ports of 127.0.0.1 | Free ones, which the outputs have |
| `args` | More flags of [`tyto serve`](../reference/cli.md), one to a line, each as `--name=value` | None |
| `program` | A tyto of your own, by its path | The release that the action is of |

The action itself gives the flags for addresses, accounts, the token and the inventory, and refuses them in `args`. All that it
starts listens on 127.0.0.1 alone.

## The outputs

| Output | Holds |
|---|---|
| `redfish` | Where Redfish answers, as `https://127.0.0.1:41234` |
| `address`, `redfish-port`, `ipmi-port` | The same in parts, for tools that take them so. `ipmi-port` is empty if [the machine has no IPMI](ipmi.md) |
| `username`, `password` | The login of the BMC |
| `act` | A program that asks [the operator API](operator.md): `ACT status` reads, and with a body in JSON it acts. It fails where the API refuses |
| `operator`, `token` | The operator API itself, as `http://127.0.0.1:41235/admin/v1`, and its token |

The password and the token are masked in the logs. [Test a tool](test-a-tool.md) says what to do by `act`: faults, pins, the
clock and more.

## Several machines

Use the action once for each, with an `id` of its own. Each has free ports, a login and an operator API of its own, so they need
no settings for that. Give each another `--deployment-id=NAME` in `args`, if their serial numbers and addresses have to differ.

## Which tyto runs

The one of the release that you name. Each release has its own version in `action.yml`, and the action fetches the program of
that version, compares it with the release's checksums, and holds what it reports to the tag and its commit. The commit
of a release does as well as its tag, so `sineferro/tyto@COMMIT # vX.Y.Z` works, as Dependabot writes it.

Name a release and not `main`: there the action has the machines of `main`, and the program of the last release, or of the next
one shortly before that is out. `program` names one of your own instead.

## When it does not start, and at the end

The step is done once the BMC answers. If tyto refuses to start, the step fails with the reason, and shows what tyto logged. The
end of the job, whether it passed or not, shows the log and stops the machine. That comes after your last step, so a step that
is to read something of the machine after a failure, as `ACT requests`, needs `if: failure()`.
