"use client";

import { useEffect, useState } from "react";
import { api } from "../lib/api";
import { Rows } from "./customer-ui";
import { Button } from "./ui/button";
import { Dialog, useConfirm } from "./ui/dialog";
import { Alert } from "./ui/feedback";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";
import { Textarea } from "./ui/textarea";

const maxBytes = 2 * 1024 * 1024;

function encode(bytes) {
  let value = "";
  for (let offset = 0; offset < bytes.length; offset += 16384) {
    value += String.fromCharCode(...bytes.subarray(offset, offset + 16384));
  }
  return btoa(value);
}

function decode(value) {
  return Uint8Array.from(atob(value), (character) => character.charCodeAt(0));
}

export function SiteFiles({ base }) {
  const endpoint = base + "/files";
  const [directory, setDirectory] = useState(".");
  const [listing, setListing] = useState(null);
  const [revision, setRevision] = useState(0);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [dialog, setDialog] = useState(null);
  const [value, setValue] = useState("");
  const confirm = useConfirm();

  useEffect(() => {
    const controller = new AbortController();
    api(endpoint, { method: "POST", body: { operation: "list", path: directory }, signal: controller.signal })
      .then((data) => { if (!controller.signal.aborted) setListing(data); })
      .catch(() => {
        if (!controller.signal.aborted) {
          setListing(null);
          setError("Files are unavailable. Check that the site uses the SFTP webroot.");
        }
      });
    return () => controller.abort();
  }, [endpoint, directory, revision]);

  function navigate(path) {
    if (path === directory) return;
    setListing(null);
    setError("");
    setDirectory(path);
  }

  function child(name) {
    return directory === "." ? name : directory + "/" + name;
  }

  async function perform(action) {
    setBusy(true);
    setError("");
    try {
      await action();
    } catch (failure) {
      setError(failure.message || "File operation failed.");
    } finally {
      setBusy(false);
    }
  }

  function request(operation, path, extra) {
    return api(endpoint, { method: "POST", body: { operation, path, ...extra } });
  }

  async function upload(files) {
    const batch = Array.from(files);
    await perform(async () => {
      try {
        for (const file of batch) {
          if (file.size > maxBytes) throw new Error(`${file.name} exceeds 2 MiB.`);
          await request("upload", child(file.name), { data: encode(new Uint8Array(await file.arrayBuffer())) });
        }
      } finally {
        setRevision((current) => current + 1);
      }
    });
  }

  function show(operation, path, initial = "") {
    setValue(initial);
    setDialog({ operation, path });
  }

  const crumbs = directory === "." ? [] : directory.split("/");
  const labels = { edit: "Edit text file", create: "Create empty file", mkdir: "Create folder", move: "Move or rename", copy: "Copy file", chmod: "Change permissions" };
  return <div className="customer-stack">
    <nav className="ui-actions" aria-label="Folders">
      <Button size="sm" variant="secondary" disabled={busy || directory === "."} onClick={() => navigate(".")}>Webroot</Button>
      {crumbs.map((part, index) => {
        const path = crumbs.slice(0, index + 1).join("/");
        return <Button key={path} size="sm" variant="secondary" disabled={busy || directory === path}
          onClick={() => navigate(path)}>{part}</Button>;
      })}
    </nav>
    {error && <Alert tone="danger">{error}</Alert>}
    <div className="ui-actions">
      <Button variant="secondary" disabled={busy} onClick={() => show("mkdir")}>New folder</Button>
      <Button variant="secondary" disabled={busy} onClick={() => show("create")}>New file</Button>
      <Button variant="secondary" disabled={busy} onClick={() => setRevision((current) => current + 1)}>Refresh</Button>
    </div>
    <div className="ui-card" onDragOver={(event) => event.preventDefault()} onDrop={(event) => {
      event.preventDefault();
      if (!busy) void upload(event.dataTransfer.files);
    }}>
      <Field label="Upload files" hint="Choose files or drop them here. Up to 2 MiB per file.">
        <Input type="file" multiple disabled={busy} onChange={(event) => {
          void upload(event.target.files);
          event.target.value = "";
        }} />
      </Field>
    </div>
    {listing?.truncated && <Alert tone="warning">The listing shows the first 1,000 directory entries.</Alert>}
    {listing?.entries?.length ? <Rows label="Site files" columns={["Name", "Size", "Actions"]}
      rows={listing.entries.map((entry) => {
        const path = child(entry.name);
        return [path, entry.directory ? <Button size="sm" variant="secondary" disabled={busy}
          onClick={() => navigate(path)}>{entry.name}</Button> : entry.name, entry.directory ? "Folder" : `${entry.size} bytes`,
        <div className="ui-actions">
          {!entry.directory && <>
            <Button size="sm" variant="secondary" disabled={busy} aria-label={`Edit ${entry.name}`} onClick={() => perform(async () => {
              const file = await request("read", path);
              show("edit", path, new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(decode(file.data)));
            })}>Edit</Button>
            <Button size="sm" variant="secondary" disabled={busy} aria-label={`Download ${entry.name}`} onClick={() => perform(async () => {
              const file = await request("download", path);
              const url = URL.createObjectURL(new Blob([decode(file.data)], { type: "application/octet-stream" }));
              const link = document.createElement("a");
              link.href = url;
              link.download = entry.name;
              link.click();
              setTimeout(() => URL.revokeObjectURL(url), 1000);
            })}>Download</Button>
            <Button size="sm" variant="secondary" disabled={busy} aria-label={`Copy ${entry.name}`} onClick={() => show("copy", path, path)}>Copy</Button>
          </>}
          <Button size="sm" variant="secondary" disabled={busy} aria-label={`Change permissions for ${entry.name}`}
            onClick={() => show("chmod", path, entry.directory ? "0750" : "0640")}>Permissions</Button>
          <Button size="sm" variant="secondary" disabled={busy} aria-label={`Move ${entry.name}`} onClick={() => show("move", path, path)}>Move</Button>
          <Button size="sm" variant="danger" disabled={busy} aria-label={`Delete ${entry.name}`} onClick={async () => {
            if (!await confirm({ title: "Delete entry?", body: entry.name, confirmLabel: "Delete", danger: true })) return;
            await perform(async () => {
              await request("delete", path, { confirm: true });
              setRevision((current) => current + 1);
            });
          }}>Delete</Button>
        </div>];
      })} /> : listing && <p>This folder is empty.</p>}
    {dialog && <Dialog open title={labels[dialog.operation]} onClose={() => { if (!busy) setDialog(null); }}>
      <form className="customer-form" onSubmit={(event) => {
        event.preventDefault();
        void perform(async () => {
          const { operation, path } = dialog;
          if (operation === "edit") {
            const bytes = new TextEncoder().encode(value);
            if (bytes.length > maxBytes) throw new Error("Text exceeds 2 MiB.");
            await request(operation, path, { data: encode(bytes) });
          } else if (operation === "chmod") {
            await request(operation, path, { mode: value });
          } else if (operation === "move" || operation === "copy") {
            await request(operation, path, { destination: value });
          } else {
            if (value.includes("/")) throw new Error("Enter a single name.");
            await request(operation, child(value));
          }
          setDialog(null);
          setRevision((current) => current + 1);
        });
      }}>
        {dialog.operation === "edit" ? <Field label={dialog.path}>
          <Textarea data-initial-focus rows={16} spellCheck={false} value={value} onChange={(event) => setValue(event.target.value)} />
        </Field> : dialog.operation === "chmod" ? <Field label="Permissions">
          <Select data-initial-focus value={value} onChange={(event) => setValue(event.target.value)}>
            {["0600", "0640", "0644", "0700", "0750", "0755"].map((mode) => <option key={mode}>{mode}</option>)}
          </Select>
        </Field> : <Field label={dialog.path ? "Path relative to the webroot" : "Name"} required>
          <Input data-initial-focus required value={value} onChange={(event) => setValue(event.target.value)} />
        </Field>}
        {error && <Alert tone="danger">{error}</Alert>}
        <Button type="submit" loading={busy}>Save</Button>
      </form>
    </Dialog>}
  </div>;
}
