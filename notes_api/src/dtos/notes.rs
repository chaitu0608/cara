use chrono::{DateTime, FixedOffset};
use ts_rs::TS;

#[derive(Debug, serde::Serialize, serde::Deserialize, TS)]
pub struct NoteDto {
    #[ts(type = "number")]
    pub id: i64,
    pub title: String,
    pub body: String,
    pub created_at: DateTime<FixedOffset>,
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

#[derive(Debug, serde::Serialize, serde::Deserialize, TS)]
pub struct CreateNote {
    pub title: String,
    pub body: String,
}

#[derive(Debug, serde::Serialize, serde::Deserialize, TS)]
pub struct UpdateNote {
    pub title: String,
    pub body: String,
}
