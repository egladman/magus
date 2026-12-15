# Terminal recordings

The README animation comes from a recorded CLI session. Edit
[the session script](core-loop.session.sh) to change the commands.
For the interactive recording, edit [showcase.go](../cmd/magus-termcast/showcase.go).

Run the recording target for the session you changed, then regenerate the SVGs.

```sh
magus run termcast-record .    # CLI
magus run termcast-showcase .  # interactive terminal
magus run termcast-generate .  # render both recordings
```

Review both themes. Commit the capture and SVGs together, and update
the image description if the sequence changed.
