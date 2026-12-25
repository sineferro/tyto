# Compare what is served with what was captured

`tyto roost compare [DIR]` proves that what tyto serves of a roost is what its captures hold. It checks the roost as
`tyto roost check` does and refuses one that fails, before it serves anything. Then, for each set whose file lists
captures, or each set `--set` names as `<tree>/<controller>/<level>`, it serves the set's primary capture, the first it
lists, as `tyto serve --platform` serves the tree, on loopback alone, with the node's time held at the first
whole second past the instant the capture shows, however long the crawl takes: the capture's start, or the latest metric
report entry Timestamp it holds where that is later. It captures the node with the capture command into a private
directory it removes, under the crawl caps the set's capture records, from the family's seeds and every path the capture
holds that none of its answers links, so that it reads what the capture read even where the family it is read as now
names other seeds than the one it was taken with. It holds every answer to the captured one: status, headers and body,
but for what is live: the Date, a `DateTime` that shows the controller's clock, where both are dates of one form, the
session and account collections' members, a metric report's times, and the ETag and length that move with them. The
framing of an answer either side gave chunked alone, `Transfer-Encoding: chunked` and `Content-Length`, is the
transport's, which any client reads either way, so it is not compared; the body is. Another transfer coding, and an
answer framed both ways, are not the transport's, and are compared. The other captures a set lists are not compared: no
start serves them. A machine beside a sanitized capture is looked through for one fault, a collection cut short: it lists
fewer members than its own count or its link to a next page says, and the capture lists more. That is a difference of the
class `cut`, which names the machine's file.

On that second the model samples every signal of `hardware.yaml`, so what the tree states is held to the capture too:
`from: "36.5"` for a sensor captured at 35.5 is a difference. A signal that no place of the capture shows is held to
nothing. What only a draw or the time moves is no difference:

- A signal that draws, as `noise(35, 1)`, or that reads one that does, is taken to read as captured where its range
  reaches the captured value. A range that cannot give it, as `noise(33, 1)` for a sensor captured at 35.5, is a
  difference, of the class `outside`.
- A `counter(...)` goes on from the captured count, so its rate is not compared: one capture shows no rate.
- A reading that repeats a sensor, in a metric report or a thermal listing, and was captured at another value than it,
  was read at another moment. It may show either; the sensor itself is compared.

```sh
tyto roost compare ~/roosts/lab --set lab/bmc/L1
```

A set that serves its capture prints `same`. One that does not prints its differences counted by class, then one line
each: the resource's path, the class, and the header's name or the JSON pointer into the body. A line of the class
`outside` names what is stated instead: the tree's `hardware.yaml` and the pointer to the signal's definition, as
`platforms/lab/hardware.yaml outside /signals/cpu1.temp0/from`. No value is printed, from either side. Any difference
exits 10. A set is listed as not compared, and exits 11 where no other set differs, when the checkout does not hold
its sanitized capture or no bundle serves it. One whose served node's capture stopped before it completed is listed
with the reason, and exits 12. A difference sits where the tree's model answers otherwise than the capture, such as a
signal, a stated row or a capability. `tyto roost compare --help` lists the classes.

Compare proves that served equals captured. It says nothing of how closely a capture, or the model built on it,
follows the hardware.
