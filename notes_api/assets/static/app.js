"use strict";

const API_BASE = "/api/notes";

const form = document.getElementById("note-form");
const formHeading = document.getElementById("form-heading");
const titleInput = document.getElementById("note-title");
const bodyInput = document.getElementById("note-body");
const submitButton = document.getElementById("submit-button");
const cancelButton = document.getElementById("cancel-button");
const errorElement = document.getElementById("error");
const listElement = document.getElementById("notes-list");
const emptyElement = document.getElementById("empty");

let editingId = null;

function showError(message) {
  errorElement.textContent = message;
  errorElement.hidden = false;
}

function clearError() {
  errorElement.textContent = "";
  errorElement.hidden = true;
}

async function readErrorMessage(response) {
  try {
    const data = await response.json();
    if (data && typeof data.message === "string" && data.message.length > 0) {
      return data.message;
    }
    if (data && typeof data.error === "string" && data.error.length > 0) {
      return data.error;
    }
  } catch (_err) {
    // The response body was not JSON; fall back to the status code below.
  }
  return "Request failed with status " + response.status;
}

async function apiRequest(path, options) {
  let response;
  try {
    response = await fetch(path, options);
  } catch (_err) {
    throw new Error("Could not reach the server. Check your connection and try again.");
  }

  if (!response.ok) {
    throw new Error(await readErrorMessage(response));
  }

  if (response.status === 204) {
    return null;
  }

  return response.json();
}

function formatCreatedAt(value) {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    return String(value);
  }
  return date.toLocaleString();
}

function resetForm() {
  editingId = null;
  form.reset();
  formHeading.textContent = "New note";
  submitButton.textContent = "Create note";
  cancelButton.hidden = true;
}

function startEdit(note) {
  clearError();
  editingId = note.id;
  titleInput.value = note.title;
  bodyInput.value = note.body;
  formHeading.textContent = "Edit note";
  submitButton.textContent = "Save changes";
  cancelButton.hidden = false;
  titleInput.focus();
}

function renderNotes(notes) {
  listElement.replaceChildren();
  emptyElement.hidden = notes.length > 0;

  for (const note of notes) {
    const item = document.createElement("li");

    const title = document.createElement("h3");
    title.textContent = note.title;

    const body = document.createElement("p");
    body.className = "note-body";
    body.textContent = note.body;

    const meta = document.createElement("p");
    meta.className = "note-meta";
    meta.textContent = "Created " + formatCreatedAt(note.created_at);

    const actions = document.createElement("div");
    actions.className = "actions";

    const editButton = document.createElement("button");
    editButton.type = "button";
    editButton.textContent = "Edit";
    editButton.addEventListener("click", () => startEdit(note));

    const deleteButton = document.createElement("button");
    deleteButton.type = "button";
    deleteButton.textContent = "Delete";
    deleteButton.addEventListener("click", () => deleteNote(note));

    actions.append(editButton, deleteButton);
    item.append(title, body, meta, actions);
    listElement.append(item);
  }
}

async function loadNotes() {
  try {
    const notes = await apiRequest(API_BASE, { method: "GET" });
    if (!Array.isArray(notes)) {
      throw new Error("The server returned an unexpected response.");
    }
    renderNotes(notes);
  } catch (err) {
    showError(err.message);
  }
}

async function deleteNote(note) {
  clearError();
  if (!window.confirm("Delete this note?")) {
    return;
  }

  try {
    await apiRequest(API_BASE + "/" + encodeURIComponent(note.id), {
      method: "DELETE",
    });
    if (editingId === note.id) {
      resetForm();
    }
    await loadNotes();
  } catch (err) {
    showError(err.message);
  }
}

form.addEventListener("submit", async (event) => {
  event.preventDefault();
  clearError();

  const title = titleInput.value.trim();
  const body = bodyInput.value.trim();
  if (title.length === 0 || body.length === 0) {
    showError("Title and body are required.");
    return;
  }

  const payload = { title, body };

  try {
    if (editingId === null) {
      await apiRequest(API_BASE, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
    } else {
      await apiRequest(API_BASE + "/" + encodeURIComponent(editingId), {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
    }
    resetForm();
    await loadNotes();
  } catch (err) {
    showError(err.message);
  }
});

cancelButton.addEventListener("click", () => {
  clearError();
  resetForm();
});

loadNotes();
