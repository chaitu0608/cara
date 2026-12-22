#![allow(clippy::unused_async)]
use axum::http::StatusCode;
use axum::routing::any;
use loco_rs::prelude::*;

use crate::dtos::common::ApiError;

/// Catch-all for unknown paths under `/api` so the static frontend fallback
/// never answers an API request.
#[debug_handler]
pub async fn not_found(State(_ctx): State<AppContext>) -> Result<Response> {
    let error = ApiError {
        code: "not_found".to_string(),
        message: "not found".to_string(),
        details: None,
    };
    Ok((StatusCode::NOT_FOUND, Json(error)).into_response())
}

pub fn routes() -> Routes {
    Routes::new()
        .prefix("/api")
        .add("/", any(not_found))
        .add("/{*rest}", any(not_found))
}
