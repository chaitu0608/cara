"use strict";

// The API this page talks to. Every request below uses one of the five
// endpoints: GET/POST /api/notes and GET/PUT/DELETE /api/notes/:id.
const API_URL = "/api/notes";

const form = document.getElementById("note-form");
const formHeading = document.getElementById("form-heading");
const titleInput = document.getElementById("title");
const bodyInput = document.getElementById("body");
const submitButton = document.getElementById("submit-button");
const cancelButton = document.getElementById("cancel-button");
const statusEl = document.getElementById("status");
const listEl = document.getElementById("notes");
const emptyEl = document.getElementById("empty");

let notes = [];
let editingId = null;

/** Show a failure message; nothing else on the page is touched. */
function showError(message) {
  statusEl.textContent = message;
  statusEl.hidden = false;
}

function clearError() {
  statusEl.textContent = "";
  statusEl.hidden = true;
}

/**
 * Call the API and return the parsed JSON body (or `null` for `204`).
 * Throws an Error carrying the API's own message when the request fails.
 */
async function api(path, options = {}) {
  let response;
  try {
    response = await fetch(path, {
      headers: { Accept: "application/json", "Content-Type": "application/json" },
      ...options,
    });
  } catch (networkError) {
    throw new Error(`Could not reach the API: ${networkError.message}`);
  }

  if (!response.ok) {
    let message = `Request failed with status ${response.status}`;
    try {
      const payload = await response.json();
      if (payload && typeof payload.message === "string" && payload.message !== "") {
        message = `${payload.message} (status ${response.status})`;
      }
    } catch (parseError) {
      // The body was not JSON; keep the status-based message.
    }
    throw new Error(message);
  }

  if (response.status === 204) {
    return null;
  }
  return response.json();
}

/** Build the list from scratch. Note text is only ever set as text. */
function render() {
  listEl.replaceChildren();
  emptyEl.hidden = notes.length > 0;

  for (const note of notes) {
    const item = document.createElement("li");

    const title = document.createElement("h3");
    title.textContent = note.title;

    const body = document.createElement("p");
    body.textContent = note.body;

    const created = document.createElement("time");
    created.dateTime = note.created_at;
    created.textContent = `Created ${note.created_at}`;

    const actions = document.createElement("div");
    actions.className = "actions";

    const editButton = document.createElement("button");
    editButton.type = "button";
    editButton.className = "secondary";
    editButton.textContent = "Edit";
    editButton.addEventListener("click", () => startEdit(note));

    const deleteButton = document.createElement("button");
    deleteButton.type = "button";
    deleteButton.className = "danger";
    deleteButton.textContent = "Delete";
    deleteButton.addEventListener("click", () => removeNote(note));

    actions.append(editButton, deleteButton);
    item.append(title, body, created, actions);
    listEl.append(item);
  }
}

async function loadNotes() {
  try {
    const loaded = await api(API_URL);
    notes = Array.isArray(loaded) ? loaded : [];
    render();
  } catch (error) {
    notes = [];
    render();
    showError(`Could not load notes: ${error.message}`);
  }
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
  formHeading.textContent = `Edit note #${note.id}`;
  submitButton.textContent = "Save changes";
  cancelButton.hidden = false;
  titleInput.focus();
}

async function handleSubmit(event) {
  event.preventDefault();
  clearError();

  const title = titleInput.value.trim();
  const body = bodyInput.value;
  if (title === "" || body.trim() === "") {
    showError("Both a title and a body are required.");
    return;
  }

  submitButton.disabled = true;
  try {
    const payload = JSON.stringify({ title, body });
    if (editingId === null) {
      await api(API_URL, { method: "POST", body: payload });
    } else {
      await api(`${API_URL}/${editingId}`, { method: "PUT", body: payload });
    }
    resetForm();
    await loadNotes();
  } catch (error) {
    showError(`Could not save the note: ${error.message}`);
  } finally {
    submitButton.disabled = false;
  }
}

async function removeNote(note) {
  clearError();
  try {
    await api(`${API_URL}/${note.id}`, { method: "DELETE" });
    if (editingId === note.id) {
      resetForm();
    }
    await loadNotes();
  } catch (error) {
    showError(`Could not delete the note: ${error.message}`);
  }
}

form.addEventListener("submit", handleSubmit);
cancelButton.addEventListener("click", () => {
  clearError();
  resetForm();
});

loadNotes();
