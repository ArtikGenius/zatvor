import { useState } from "preact/hooks";
import { t } from "../i18n";
import { store, type Failure, type Snapshot } from "../store";
import { Modal } from "./Modal";

/** The API's import body limit leaves this much for the text (see MAX_PICK in the core). */
const MAX_FILE = 63 * 1024;

/** Paste, drop a file or open one, then one import request. The text lives only here, and only until it is sent. */
export function AddDialog({ open, snap, onClose }: { open: boolean; snap: Snapshot; onClose: () => void }) {
  const [text, setText] = useState("");
  const [error, setError] = useState<Failure | undefined>();
  const [over, setOver] = useState(false);
  const sending = !!snap.busy.import;

  /** Closing without sending drops what was pasted (it may be a subscription link). */
  const close = () => {
    setText("");
    setError(undefined);
    onClose();
  };

  const submit = async () => {
    if (sending || !text.trim()) return;
    setError(undefined);
    const result = await store.importText(text);
    if (result === "skipped") return;
    if ("hint" in result) {
      setError(result);
      return;
    }
    setText("");
    onClose();
  };

  const take = (value: string | undefined) => {
    if (value === undefined) return;
    setText(value.replace(/^﻿/, ""));
    setError(undefined);
  };

  const drop = async (e: DragEvent) => {
    e.preventDefault();
    setOver(false);
    const file = e.dataTransfer?.files[0];
    if (!file) return;
    if (file.size > MAX_FILE) {
      setError({ text: t("error.file_too_large"), hint: t("error.file_too_large.hint") });
      return;
    }
    try {
      take(await file.text());
    } catch {
      setError({ text: t("error.file_unreadable"), hint: t("error.file_unreadable.hint") });
    }
  };

  return (
    <Modal
      id="add-dialog"
      open={open}
      labelledBy="add-title"
      onClose={close}
      className={over ? "modal-over" : ""}
      onDrop={(e) => void drop(e)}
      onDragOver={(e) => {
        e.preventDefault();
        setOver(true);
      }}
      onDragLeave={() => setOver(false)}
    >
      <h2 id="add-title">{t("add.title")}</h2>
      <p class="muted">{over ? t("add.drop") : t("add.text")}</p>
      <label for="import-text">{t("add.label")}</label>
      <textarea
        id="import-text"
        rows={5}
        spellcheck={false}
        autocomplete="off"
        value={text}
        onInput={(e) => take((e.target as HTMLTextAreaElement).value)}
      />
      <div class="info">
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
          <circle cx="12" cy="12" r="9" />
          <path d="M12 11v5M12 8h.01" />
        </svg>
        <span>{t("add.device")}</span>
      </div>
      {error && (
        <div class="failure" id="import-error" role="alert">
          <div>{error.text}</div>
          <div class="muted">{error.hint}</div>
        </div>
      )}
      <div class="dialog-actions dialog-actions-split">
        <button class="link" onClick={() => void store.pickFile().then(take)}>
          {t("add.file")}
        </button>
        <span class="spacer" />
        <button class="button" onClick={close}>
          {t("add.close")}
        </button>
        <button id="import-submit" class="button button-strong" disabled={sending || !text.trim()} onClick={() => void submit()}>
          {sending ? t("add.sending") : t("add.submit")}
        </button>
      </div>
    </Modal>
  );
}
