#![allow(clippy::unused_async)]
use axum::http::StatusCode;
use loco_rs::prelude::*;

use crate::{
    dtos::{
        common::ApiError,
        notes::{CreateNote, NoteDto, UpdateNote},
    },
    models::_entities::notes::{ActiveModel, Column, Entity},
};

/// Build an error response shaped as the [`ApiError`] envelope.
fn error_response(status: StatusCode, code: &str, message: &str) -> Response {
    let error = ApiError {
        code: code.to_string(),
        message: message.to_string(),
        details: None,
    };
    (status, Json(error)).into_response()
}

/// Build a 404 response shaped as the [`ApiError`] envelope.
fn not_found(message: &str) -> Response {
    error_response(StatusCode::NOT_FOUND, "not_found", message)
}

/// Both `title` and `body` are required: reject a missing (blank) value with
/// `422 Unprocessable Entity`. The title is stored trimmed.
fn validate(title: &str, body: &str) -> std::result::Result<(String, String), Response> {
    let title = title.trim();
    if title.is_empty() {
        return Err(error_response(
            StatusCode::UNPROCESSABLE_ENTITY,
            "validation_error",
            "title is required",
        ));
    }
    if body.trim().is_empty() {
        return Err(error_response(
            StatusCode::UNPROCESSABLE_ENTITY,
            "validation_error",
            "body is required",
        ));
    }
    Ok((title.to_string(), body.to_string()))
}

/// `GET /api/notes` — every note, oldest first.
#[debug_handler]
async fn list(State(ctx): State<AppContext>) -> Result<Response> {
    let items = Entity::find().order_by_asc(Column::Id).all(&ctx.db).await?;
    let notes: Vec<NoteDto> = items.into_iter().map(NoteDto::from).collect();

    Ok(Json(notes).into_response())
}

/// `GET /api/notes/:id`
#[debug_handler]
async fn get_one(State(ctx): State<AppContext>, Path(id): Path<i64>) -> Result<Response> {
    let Some(model) = Entity::find_by_id(id).one(&ctx.db).await? else {
        return Ok(not_found("note not found"));
    };

    Ok(Json(NoteDto::from(model)).into_response())
}

/// `POST /api/notes`
#[debug_handler]
async fn create(State(ctx): State<AppContext>, Json(params): Json<CreateNote>) -> Result<Response> {
    let (title, body) = match validate(&params.title, &params.body) {
        Ok(values) => values,
        Err(response) => return Ok(response),
    };

    let item = ActiveModel {
        title: Set(title),
        body: Set(body),
        created_at: Set(chrono::Utc::now().into()),
        ..Default::default()
    };
    let item = item.insert(&ctx.db).await?;

    Ok((StatusCode::CREATED, Json(NoteDto::from(item))).into_response())
}

/// `PUT /api/notes/:id`
#[debug_handler]
async fn update(
    State(ctx): State<AppContext>,
    Path(id): Path<i64>,
    Json(params): Json<UpdateNote>,
) -> Result<Response> {
    let Some(model) = Entity::find_by_id(id).one(&ctx.db).await? else {
        return Ok(not_found("note not found"));
    };

    let (title, body) = match validate(&params.title, &params.body) {
        Ok(values) => values,
        Err(response) => return Ok(response),
    };

    let mut item = model.into_active_model();
    item.title = Set(title);
    item.body = Set(body);
    let item = item.update(&ctx.db).await?;

    Ok(Json(NoteDto::from(item)).into_response())
}

/// `DELETE /api/notes/:id`
#[debug_handler]
async fn remove(State(ctx): State<AppContext>, Path(id): Path<i64>) -> Result<Response> {
    let Some(model) = Entity::find_by_id(id).one(&ctx.db).await? else {
        return Ok(not_found("note not found"));
    };

    model.into_active_model().delete(&ctx.db).await?;

    Ok(StatusCode::NO_CONTENT.into_response())
}

pub fn routes() -> Routes {
    Routes::new()
        .prefix("/api/notes")
        .add("/", get(list))
        .add("/", post(create))
        .add("/{id}", get(get_one))
        .add("/{id}", put(update))
        .add("/{id}", delete(remove))
}
