use sea_orm::prelude::DateTimeWithTimeZone;
use ts_rs::TS;

/// A note as the API returns it: `id`, `title`, `body` and `created_at`.
#[derive(serde::Serialize, serde::Deserialize, TS)]
pub struct NoteDto {
    #[ts(type = "number")]
    pub id: i64,
    pub title: String,
    pub body: String,
    #[ts(type = "string")]
    pub created_at: DateTimeWithTimeZone,
}

impl From<crate::models::_entities::notes::Model> for NoteDto {
    fn from(m: crate::models::_entities::notes::Model) -> Self {
        Self {
            id: m.id,
            title: m.title,
            body: m.body,
            created_at: m.created_at,
        }
    }
}

/// `POST /api/notes` body. Both fields are required.
#[derive(serde::Serialize, serde::Deserialize, TS)]
pub struct CreateNote {
    pub title: String,
    pub body: String,
}

/// `PUT /api/notes/:id` body. Replaces the note's `title` and `body`.
#[derive(serde::Serialize, serde::Deserialize, TS)]
pub struct UpdateNote {
    pub title: String,
    pub body: String,
}
