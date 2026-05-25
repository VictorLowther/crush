uGet output from a background shell by ID; set wait=true to block until completion. Stdout and stderr are interleaved in a single stream.

<features>
- Retrieve current output from running background processes
- Block until completion with `wait=true`
- Control output size with the `lines` parameter (default 100, max 3000)
</features>

<tips>
- Use this when you need new output from a background process
- When bash output is truncated, the truncation notice includes a "Background shell ID" you can use here
- The `lines` parameter controls how many trailing lines to return (default 100, max 3000)
- For larger outputs, increase `lines` to retrieve more context
</tips>