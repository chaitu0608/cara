#![allow(clippy::unused_async)]
//! Answers unknown `/api/...` paths with a JSON `404`.
//!
//! The frontend is served at `/` by the static-file middleware, which acts as
//! the app's fallback service. Without this catch-all, a path such as
//! `/api/nope` would fall through to that service. Registering the wildcard
//! inside the router keeps every `/api` path in the JSON API.

use axum::http::StatusCode;
use loco_rs::prelude::*;

use crate::dtos::common::ApiError;

#[debug_handler]
async fn not_found() -> Response {
    let error = ApiError {
        code: "not_found".to_string(),
        message: "unknown API endpoint".to_string(),
        details: None,
    };

    (StatusCode::NOT_FOUND, Json(error)).into_response()
}

pub fn routes() -> Routes {
    Routes::new()
        .prefix("/api")
        .add("/", axum::routing::any(not_found))
        .add("/{*rest}", axum::routing::any(not_found))
}
