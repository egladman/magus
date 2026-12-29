---
title: Charm diagnostics
page_type: overview
description: Landing page for MGS6xxx diagnostics that flag problems with how a charm's JSON Patch interacts with a target's command.
tags: [charms, diagnostics, error codes, MGS6xxx, json-patch, describe, argv]
---

# Charm diagnostics

If a [charm](../../../concepts/charms.md) fails to patch a command,
compare the expected arguments with those the target passes.

## Codes

- [MGS6001](MGS6001.md): a charm's patch is well-formed but does not apply to the target's command.
- [MGS6002](MGS6002.md): a run spells a built-in charm by its retired name, such as `relock` for `update`.
