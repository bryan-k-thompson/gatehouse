# Does Gatehouse decide as the old tool did?

[GUARANTEES.md](GUARANTEES.md) lists every promise the old tool made and what became of it. `replay` checks the gate against real past decisions.

## Replay your own logs

This reads the old tool's logs on your machine and prints counts and kinds of differences. It prints no names, titles, paths, commits or messages, changes nothing, and uses no network.

From the `product` folder:

```
go run ./test/parity/replay -logs FOLDER
```

`FOLDER` is where the old tool keeps its state: the folder with one folder per project, each with a `history` folder inside. To do one project, give that project's folder. If it says many merges "are not in the checkout", run `git fetch` in that project, or say where it is:

```
go run ./test/parity/replay -logs FOLDER/PROJECT -repo PATH-TO-CHECKOUT
```

It compares:

- each time the old gate said yes or stopped for a person (`history/merges.jsonl`),
- each finished review, asking whether the change could merge on it with no word from a person (`history/drc.jsonl`),

and counts what else was recorded (`events*.jsonl`) by whether Gatehouse records it too.

"Differences nobody has explained" should be 0; the command ends with code 1 if it is not. Send those lines as they are: they hold only Gatehouse's own words. The old tool did not log its refusals, so this cannot tell whether Gatehouse refuses everything it refused.

## Replay a cases file

`go run ./test/parity/replay [-ids] cases.jsonl` takes one decision a line: an `id`, a `group`, the `old` answer and the `facts` (`engine.Facts`). `replay/testdata/cases.jsonl` is a made-up example. `-ids` lists the unexplained ones. Cases built from a real project hold its commit ids: keep them out of this repository.
