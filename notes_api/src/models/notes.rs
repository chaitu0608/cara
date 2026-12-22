use chrono::Local;
use sea_orm::{entity::prelude::*, ActiveValue};

pub use super::_entities::notes::{self, ActiveModel, Entity, Model};
pub type Notes = Entity;

#[async_trait::async_trait]
impl ActiveModelBehavior for ActiveModel {
    async fn before_save<C>(mut self, _db: &C, insert: bool) -> Result<Self, DbErr>
    where
        C: ConnectionTrait,
    {
        if insert {
            self.created_at = ActiveValue::Set(Local::now().fixed_offset());
        }
        Ok(self)
    }
}
