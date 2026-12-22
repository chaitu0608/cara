Build a Notes application in Rust with the Loco framework (loco.rs): a REST API and a small browser frontend for it. Work in the workspace directory, which is empty.

Create the app
1. Generate a fresh application named `notes_api` with `loco new`: REST API style, SQLite database, the simplest background worker option, no asset pipeline. Run `loco new --help` first to find the flags that avoid interactive prompts.
2. Add a `notes` model with the fields id, title (string), body (text) and created_at. Title and body are required. Loco's generators can write most of the code (see `cargo loco generate --help`); check what they produce.

API
3. Implement these JSON endpoints at exactly these paths. A returned note includes id, title, body and created_at.
   - POST /api/notes creates a note and returns it
   - GET /api/notes lists all notes
   - GET /api/notes/:id returns one note
   - PUT /api/notes/:id updates the title and body and returns the note
   - DELETE /api/notes/:id deletes a note
   GET, PUT and DELETE of an id that does not exist return 404. So does GET of a note that has been deleted.

Tests
4. In tests/requests/notes.rs write a separate request test for every endpoint: create, list, get, update and delete. Each one checks the status code and the returned data or the effect on stored data, not only that the request succeeded. Add tests that a missing id returns 404 and that a deleted note returns 404.
5. Run `cargo test` and fix the application until every test passes, including the ones Loco generated.

Frontend
6. Write a minimal frontend in plain HTML, CSS and JavaScript, with no framework, build step or external files. It must list, create, edit and delete notes through the API above, and show an error message when a request fails. Insert note text into the page as text, never as HTML.
7. Serve it from the Loco application itself at `/`, using Loco's static file middleware. Look up its configuration if you are unsure. The API must keep working next to it, and an unknown path under /api must not return the frontend.

Check the real server
8. Build the application, then start it in the background. Find the port it really listens on from its configuration or startup log. If that port is already in use by something else, use another one.
9. With real curl requests against the running server, check all of this and print each status code and response body:
   - create a note, list notes, get it, update it, get it again and see the change
   - delete it, then see that getting it returns 404
   - GET, PUT and DELETE of an id that never existed return 404
   - `/` returns the frontend, and every script and stylesheet it refers to returns 200 with the right content
   Compare the results with what they should be. If anything is wrong, fix it, run `cargo test` again and repeat these checks.
10. Read through the frontend code once and check that every request it makes uses a path, method and JSON fields that the API accepts.

Finish
11. Stop the server you started, and only that one. Confirm that its port is free.
12. Leave a clean project directory: remove logs, process ID files, scratch scripts and the SQLite database files created while testing. The application must create its database again by itself on the next start. The target directory may stay.

Report the test results and the status codes you saw in your final answer.
