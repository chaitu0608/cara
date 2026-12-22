use loco_rs::testing::prelude::*;
use notes_api::{
    app::App,
    dtos::notes::NoteDto,
    models::_entities::notes::{self, Entity},
};
use sea_orm::EntityTrait;
use serial_test::serial;

#[tokio::test]
#[serial]
async fn can_create_note() {
    request::<App, _, _>(|request, ctx| async move {
        let payload = serde_json::json!({
            "title": "First note",
            "body": "Hello from the create test"
        });

        let response = request.post("/api/notes").json(&payload).await;
        assert_eq!(response.status_code(), 201);

        let created: NoteDto = response.json();
        assert!(created.id > 0);
        assert_eq!(created.title, "First note");
        assert_eq!(created.body, "Hello from the create test");

        let stored = Entity::find_by_id(created.id)
            .one(&ctx.db)
            .await
            .expect("querying the created note should succeed")
            .expect("the created note should be stored in the database");
        assert_eq!(stored.title, created.title);
        assert_eq!(stored.body, created.body);
        assert_eq!(stored.created_at, created.created_at);
    })
    .await;
}

#[tokio::test]
#[serial]
async fn can_list_notes() {
    request::<App, _, _>(|request, ctx| async move {
        let first: NoteDto = request
            .post("/api/notes")
            .json(&serde_json::json!({ "title": "Alpha", "body": "First body" }))
            .await
            .json();
        let second: NoteDto = request
            .post("/api/notes")
            .json(&serde_json::json!({ "title": "Beta", "body": "Second body" }))
            .await
            .json();

        let response = request.get("/api/notes").await;
        assert_eq!(response.status_code(), 200);

        let notes: Vec<NoteDto> = response.json();
        assert_eq!(notes.len(), 2);
        assert_eq!(notes[0].id, first.id);
        assert_eq!(notes[0].title, "Alpha");
        assert_eq!(notes[0].body, "First body");
        assert_eq!(notes[1].id, second.id);
        assert_eq!(notes[1].title, "Beta");
        assert_eq!(notes[1].body, "Second body");

        let stored = Entity::find()
            .all(&ctx.db)
            .await
            .expect("listing stored notes should succeed");
        assert_eq!(stored.len(), 2);
    })
    .await;
}

#[tokio::test]
#[serial]
async fn can_get_note() {
    request::<App, _, _>(|request, ctx| async move {
        let created: NoteDto = request
            .post("/api/notes")
            .json(&serde_json::json!({
                "title": "Read me",
                "body": "A note to fetch by id"
            }))
            .await
            .json();

        let response = request.get(&format!("/api/notes/{}", created.id)).await;
        assert_eq!(response.status_code(), 200);

        let fetched: NoteDto = response.json();
        assert_eq!(fetched.id, created.id);
        assert_eq!(fetched.title, "Read me");
        assert_eq!(fetched.body, "A note to fetch by id");
        assert_eq!(fetched.created_at, created.created_at);

        let stored = Entity::find_by_id(created.id)
            .one(&ctx.db)
            .await
            .expect("querying the note should succeed")
            .expect("the fetched note should exist in the database");
        assert_eq!(stored.title, fetched.title);
        assert_eq!(stored.body, fetched.body);
    })
    .await;
}

#[tokio::test]
#[serial]
async fn can_update_note() {
    request::<App, _, _>(|request, ctx| async move {
        let created: NoteDto = request
            .post("/api/notes")
            .json(&serde_json::json!({
                "title": "Before",
                "body": "Original body"
            }))
            .await
            .json();

        let response = request
            .put(&format!("/api/notes/{}", created.id))
            .json(&serde_json::json!({
                "title": "After",
                "body": "Updated body"
            }))
            .await;
        assert_eq!(response.status_code(), 200);

        let updated: NoteDto = response.json();
        assert_eq!(updated.id, created.id);
        assert_eq!(updated.title, "After");
        assert_eq!(updated.body, "Updated body");
        assert_eq!(updated.created_at, created.created_at);

        let stored = Entity::find_by_id(created.id)
            .one(&ctx.db)
            .await
            .expect("querying the updated note should succeed")
            .expect("the updated note should still exist");
        assert_eq!(stored.title, "After");
        assert_eq!(stored.body, "Updated body");
        assert_eq!(stored.created_at, created.created_at);

        let response = request.get(&format!("/api/notes/{}", created.id)).await;
        assert_eq!(response.status_code(), 200);
        let fetched: NoteDto = response.json();
        assert_eq!(fetched.title, "After");
        assert_eq!(fetched.body, "Updated body");
    })
    .await;
}

#[tokio::test]
#[serial]
async fn can_delete_note() {
    request::<App, _, _>(|request, ctx| async move {
        let created: NoteDto = request
            .post("/api/notes")
            .json(&serde_json::json!({
                "title": "Temporary",
                "body": "This note will be deleted"
            }))
            .await
            .json();

        let response = request.delete(&format!("/api/notes/{}", created.id)).await;
        assert_eq!(response.status_code(), 204);

        let stored = Entity::find_by_id(created.id)
            .one(&ctx.db)
            .await
            .expect("querying the deleted note should succeed");
        assert!(
            stored.is_none(),
            "the deleted note must be removed from the database"
        );
    })
    .await;
}

#[tokio::test]
#[serial]
async fn missing_id_returns_404() {
    request::<App, _, _>(|request, _ctx| async move {
        let missing_id = 999_999;

        let get_response = request.get(&format!("/api/notes/{missing_id}")).await;
        assert_eq!(get_response.status_code(), 404);

        let put_response = request
            .put(&format!("/api/notes/{missing_id}"))
            .json(&serde_json::json!({
                "title": "Nope",
                "body": "There is no note here"
            }))
            .await;
        assert_eq!(put_response.status_code(), 404);

        let delete_response = request.delete(&format!("/api/notes/{missing_id}")).await;
        assert_eq!(delete_response.status_code(), 404);
    })
    .await;
}

#[tokio::test]
#[serial]
async fn deleted_note_returns_404() {
    request::<App, _, _>(|request, _ctx| async move {
        let created: NoteDto = request
            .post("/api/notes")
            .json(&serde_json::json!({
                "title": "Gone soon",
                "body": "Fetch me after deleting"
            }))
            .await
            .json();

        let delete_response = request.delete(&format!("/api/notes/{}", created.id)).await;
        assert_eq!(delete_response.status_code(), 204);

        let get_response = request.get(&format!("/api/notes/{}", created.id)).await;
        assert_eq!(get_response.status_code(), 404);

        let put_response = request
            .put(&format!("/api/notes/{}", created.id))
            .json(&serde_json::json!({
                "title": "Too late",
                "body": "This note was deleted"
            }))
            .await;
        assert_eq!(put_response.status_code(), 404);

        let delete_again = request.delete(&format!("/api/notes/{}", created.id)).await;
        assert_eq!(delete_again.status_code(), 404);

        assert!(notes::Entity::find_by_id(created.id)
            .one(&_ctx.db)
            .await
            .expect("querying notes should succeed")
            .is_none());
    })
    .await;
}
