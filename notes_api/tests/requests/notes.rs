//! Request tests for the Notes API: one test per endpoint, plus the 404 cases.
//!
//! Every test asserts the status code *and* the returned data (or the effect on
//! the stored rows), never just that the request succeeded.

use loco_rs::testing::prelude::*;
use notes_api::{app::App, models::_entities::notes};
use sea_orm::EntityTrait;
use serial_test::serial;

const NOTES: &str = "/api/notes";

/// A stored note row, looked up straight from the database.
async fn stored_note(ctx: &loco_rs::app::AppContext, id: i64) -> Option<notes::Model> {
    notes::Entity::find_by_id(id)
        .one(&ctx.db)
        .await
        .expect("querying notes should succeed")
}

#[tokio::test]
#[serial]
async fn can_create_a_note() {
    request::<App, _, _>(|request, ctx| async move {
        let payload = serde_json::json!({
            "title": "First note",
            "body": "Hello from the create test"
        });

        let response = request.post(NOTES).json(&payload).await;
        assert_eq!(response.status_code(), 201, "create should answer 201");

        let body: serde_json::Value = serde_json::from_str(&response.text()).unwrap();
        let id = body["id"].as_i64().expect("the created note has an id");
        assert_eq!(body["title"], "First note");
        assert_eq!(body["body"], "Hello from the create test");
        assert!(
            body["created_at"].as_str().is_some_and(|v| !v.is_empty()),
            "the created note carries a created_at timestamp"
        );

        // The row really is in the database, with the same values.
        let saved = stored_note(&ctx, id)
            .await
            .expect("the created note should be stored");
        assert_eq!(saved.title, "First note");
        assert_eq!(saved.body, "Hello from the create test");
    })
    .await;
}

#[tokio::test]
#[serial]
async fn can_list_notes() {
    request::<App, _, _>(|request, ctx| async move {
        let first = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "One", "body": "body one" }))
            .await;
        assert_eq!(first.status_code(), 201);

        let second = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "Two", "body": "body two" }))
            .await;
        assert_eq!(second.status_code(), 201);

        let response = request.get(NOTES).await;
        assert_eq!(response.status_code(), 200, "list should answer 200");

        let body: serde_json::Value = serde_json::from_str(&response.text()).unwrap();
        let items = body.as_array().expect("list returns a JSON array");
        let titles: Vec<&str> = items
            .iter()
            .map(|item| item["title"].as_str().unwrap())
            .collect();
        assert_eq!(titles, vec!["One", "Two"], "both notes are listed in order");
        assert_eq!(items[1]["body"], "body two");
        assert!(items[0]["id"].as_i64().is_some());
        assert!(items[0]["created_at"].as_str().is_some());

        // The listing agrees with what is stored.
        let stored = notes::Entity::find()
            .all(&ctx.db)
            .await
            .expect("querying notes should succeed");
        assert_eq!(stored.len(), 2);
    })
    .await;
}

#[tokio::test]
#[serial]
async fn can_get_one_note() {
    request::<App, _, _>(|request, ctx| async move {
        let created = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "Read me", "body": "a body" }))
            .await;
        assert_eq!(created.status_code(), 201);
        let created_body: serde_json::Value = serde_json::from_str(&created.text()).unwrap();
        let id = created_body["id"].as_i64().unwrap();

        let response = request.get(&format!("{NOTES}/{id}")).await;
        assert_eq!(response.status_code(), 200, "get should answer 200");

        let body: serde_json::Value = serde_json::from_str(&response.text()).unwrap();
        assert_eq!(body["id"], id);
        assert_eq!(body["title"], "Read me");
        assert_eq!(body["body"], "a body");
        assert_eq!(body["created_at"], created_body["created_at"]);

        let stored = stored_note(&ctx, id).await.expect("the note is stored");
        assert_eq!(stored.title, "Read me");
    })
    .await;
}

#[tokio::test]
#[serial]
async fn can_update_a_note() {
    request::<App, _, _>(|request, ctx| async move {
        let created = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "Before", "body": "old body" }))
            .await;
        assert_eq!(created.status_code(), 201);
        let created_body: serde_json::Value = serde_json::from_str(&created.text()).unwrap();
        let id = created_body["id"].as_i64().unwrap();

        let response = request
            .put(&format!("{NOTES}/{id}"))
            .json(&serde_json::json!({ "title": "After", "body": "new body" }))
            .await;
        assert_eq!(response.status_code(), 200, "update should answer 200");

        let body: serde_json::Value = serde_json::from_str(&response.text()).unwrap();
        assert_eq!(body["id"], id);
        assert_eq!(body["title"], "After");
        assert_eq!(body["body"], "new body");
        assert_eq!(
            body["created_at"], created_body["created_at"],
            "updating does not change created_at"
        );

        // The stored row changed too.
        let stored = stored_note(&ctx, id).await.expect("the note is stored");
        assert_eq!(stored.title, "After");
        assert_eq!(stored.body, "new body");

        // ...and a follow-up read returns the new values.
        let reread = request.get(&format!("{NOTES}/{id}")).await;
        assert_eq!(reread.status_code(), 200);
        let reread_body: serde_json::Value = serde_json::from_str(&reread.text()).unwrap();
        assert_eq!(reread_body["title"], "After");
        assert_eq!(reread_body["body"], "new body");
    })
    .await;
}

#[tokio::test]
#[serial]
async fn can_delete_a_note() {
    request::<App, _, _>(|request, ctx| async move {
        let created = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "Delete me", "body": "gone soon" }))
            .await;
        assert_eq!(created.status_code(), 201);
        let created_body: serde_json::Value = serde_json::from_str(&created.text()).unwrap();
        let id = created_body["id"].as_i64().unwrap();

        let response = request.delete(&format!("{NOTES}/{id}")).await;
        assert_eq!(
            response.status_code(),
            204,
            "delete should answer 204 No Content"
        );

        // The row is gone from the database and the list is empty again.
        assert!(
            stored_note(&ctx, id).await.is_none(),
            "the deleted note is no longer stored"
        );
        let list = request.get(NOTES).await;
        assert_eq!(list.status_code(), 200);
        let items: serde_json::Value = serde_json::from_str(&list.text()).unwrap();
        assert_eq!(items.as_array().unwrap().len(), 0);
    })
    .await;
}

#[tokio::test]
#[serial]
async fn a_deleted_note_answers_404() {
    request::<App, _, _>(|request, _ctx| async move {
        let created = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "Short lived", "body": "soon gone" }))
            .await;
        assert_eq!(created.status_code(), 201);
        let created_body: serde_json::Value = serde_json::from_str(&created.text()).unwrap();
        let id = created_body["id"].as_i64().unwrap();

        let deleted = request.delete(&format!("{NOTES}/{id}")).await;
        assert_eq!(deleted.status_code(), 204);

        let response = request.get(&format!("{NOTES}/{id}")).await;
        assert_eq!(
            response.status_code(),
            404,
            "getting a deleted note answers 404"
        );
        let body: serde_json::Value = serde_json::from_str(&response.text()).unwrap();
        assert_eq!(body["code"], "not_found");
    })
    .await;
}

#[tokio::test]
#[serial]
async fn a_missing_id_answers_404() {
    request::<App, _, _>(|request, _ctx| async move {
        let missing_id = 999_999;

        let get = request.get(&format!("{NOTES}/{missing_id}")).await;
        assert_eq!(get.status_code(), 404, "GET of a missing id answers 404");
        let body: serde_json::Value = serde_json::from_str(&get.text()).unwrap();
        assert_eq!(body["code"], "not_found");

        let put = request
            .put(&format!("{NOTES}/{missing_id}"))
            .json(&serde_json::json!({ "title": "Nope", "body": "still nope" }))
            .await;
        assert_eq!(put.status_code(), 404, "PUT of a missing id answers 404");
        let body: serde_json::Value = serde_json::from_str(&put.text()).unwrap();
        assert_eq!(body["code"], "not_found");

        let delete = request.delete(&format!("{NOTES}/{missing_id}")).await;
        assert_eq!(
            delete.status_code(),
            404,
            "DELETE of a missing id answers 404"
        );
        let body: serde_json::Value = serde_json::from_str(&delete.text()).unwrap();
        assert_eq!(body["code"], "not_found");
    })
    .await;
}

#[tokio::test]
#[serial]
async fn a_note_needs_a_title_and_a_body() {
    request::<App, _, _>(|request, _ctx| async move {
        let blank_title = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "   ", "body": "a body" }))
            .await;
        assert_eq!(blank_title.status_code(), 422, "a blank title is rejected");

        let blank_body = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "A title", "body": "" }))
            .await;
        assert_eq!(blank_body.status_code(), 422, "a blank body is rejected");

        let missing_field = request
            .post(NOTES)
            .json(&serde_json::json!({ "title": "Only a title" }))
            .await;
        assert_eq!(
            missing_field.status_code(),
            422,
            "a missing body field is rejected"
        );

        let list = request.get(NOTES).await;
        assert_eq!(list.status_code(), 200);
        let items: serde_json::Value = serde_json::from_str(&list.text()).unwrap();
        assert_eq!(
            items.as_array().unwrap().len(),
            0,
            "no invalid note was stored"
        );
    })
    .await;
}

#[tokio::test]
#[serial]
async fn the_frontend_is_served_at_the_root() {
    request::<App, _, _>(|request, _ctx| async move {
        let index = request.get("/").await;
        assert_eq!(index.status_code(), 200, "`/` serves the frontend");
        let html = index.text();
        assert!(html.contains("<title>Notes</title>"));
        assert!(html.contains("/app.js"));
        assert!(html.contains("/styles.css"));

        let script = request.get("/app.js").await;
        assert_eq!(script.status_code(), 200);

        let styles = request.get("/styles.css").await;
        assert_eq!(styles.status_code(), 200);
    })
    .await;
}

#[tokio::test]
#[serial]
async fn an_unknown_api_path_is_not_the_frontend() {
    request::<App, _, _>(|request, _ctx| async move {
        let response = request.get("/api/does-not-exist").await;
        assert_eq!(
            response.status_code(),
            404,
            "an unknown `/api` path answers 404"
        );

        let body: serde_json::Value = serde_json::from_str(&response.text()).unwrap();
        assert_eq!(body["code"], "not_found");
        assert!(
            body["title"].is_null() && !response.text().contains("<html"),
            "the frontend is never returned for an `/api` path"
        );
    })
    .await;
}
