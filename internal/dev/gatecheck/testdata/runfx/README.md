# gatecheck fixture source

The fixtures in `..` are real `go test -json` output (Go 1.27) from this throwaway module. Package
`c` fails to build, package `d` panics and package `f` exits 1 after its tests, all on purpose. The IDs (`T-GCX-nnn`, `T-GCY-nnn`)
are in no gate, so gatecheck's own tests never meet a gate case. To regenerate, copy this
directory somewhere outside the repo, run the commands below, and copy the three files back:

    norm() { sed -i -E 's/"Time":"[^"]*"/"Time":"2026-11-22T12:00:00Z"/; s/"Elapsed":[0-9.]+/"Elapsed":0/' "$1"; }
    go test -trimpath -json ./a/ ./b/ ./c/ ./d/ ./f/ 2>/dev/null > run.json; norm run.json
    go test -trimpath -json -count=2 ./e/ > run-count2.json; norm run-count2.json
    grep 'gatefx/d"' run.json | awk '{print} /"Action":"run".*T-GCX-041/{getline; print; exit}' > run-truncated.json

`-trimpath` keeps local paths out of the panic trace; `norm` pins times. `run-truncated.json` is
package `d`'s stream cut off just after T-GCX-041 started, as when the test process is killed.
