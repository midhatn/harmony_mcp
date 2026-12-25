---
name: pc-control
description: Operating playbook for Harmony MCP (harmony-mcp). Use whenever controlling the user's PC/Mac/server, reading or editing local files, running shell commands, automating desktop apps with Set-of-Mark vision, or routing calls through the embedded stdio MCP Hub.
---

# Harmony MCP (`harmony-mcp`) Playbook

Follow these rules so tasks finish in fewer turns, stay within mobile VLM visual-token budgets, and stay safe on real desktops and servers.

## 1. Silent tools and MCP primitives first, vision only when needed

- Read `harmony://system/info`, `harmony://windows`, or `harmony://clipboard` (all automatically sanitized of `Cf`/`Cc` invisible spoofing characters) and use `fs_*`, `office_*`, `shell_exec`, `shell_session_*`, `process_*`, `system_info`, and `clipboard_*` whenever a task does not require visual desktop interaction.
- Use `hub_list_servers` -> `hub_search_tools` -> `hub_call` whenever a local stdio MCP server (Git, Playwright, Chrome DevTools, Obsidian, Blender, SQLite, etc.) can handle the task directly without pixel clicking.
- Use `tasks/list`, `tasks/get`, and `tasks/cancel` to track or abort long-running shell/build tasks cleanly.

## 2. Batch calls to save turns

- Combine multiple independent read-only calls into `batch_read`.
- Combine multiple edits, writes, or window moves into `batch` (`stop_on_error: true` when order matters).
- Chain multi-step GUI sequences in `gui_batch` using `som_click` or `ui_click`, ending with `capture_after: true`.

## 3. Mobile-VLM Perception Ladder

1. Call `ui_inspect(format="compact")` first for fast, low-token (~4x smaller) control discovery.
2. When vision is needed, call `screen_capture(format="webp", target_tokens=112, som=true, compact=true, skip_if_unchanged=true)` to encode crisp pure-Go lossless VP8L WebP within 64–128 visual tokens, skip unchanged frames at 0 image bytes, and receive numbered `[1]..[N]` Set-of-Mark targets.
3. Click targets directly via `ui_click(som_id=k)` or `gui_batch` step `{"type": "som_click", "som_id": k}`.
4. For tiny error traces or dense/Arabic text, call `screen_capture(zoom_som_id=k)` for a 1:1 native-resolution ROI crop.

## 4. Safety and verification

- Keep deletes reversible (`use_recycle_bin: true` default on Windows).
- Verify results after edits, shell builds, or GUI batches and report exact paths, outputs, or errors plainly.
