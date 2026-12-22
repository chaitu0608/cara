use loco_rs::schema::*;
use sea_orm::sea_query::Table;
use sea_orm_migration::prelude::*;

#[derive(DeriveMigrationName)]
pub struct Migration;

/// The `notes` table: `id`, `title`, `body` and `created_at`.
///
/// Written out by hand instead of with `create_table` so the table has a
/// single timestamp (`created_at`) rather than the automatic
/// `created_at` + `updated_at` pair.
#[async_trait::async_trait]
impl MigrationTrait for Migration {
    async fn up(&self, m: &SchemaManager) -> Result<(), DbErr> {
        let stmt = Table::create()
            .table(Notes::Table)
            .if_not_exists()
            .col(big_pk_auto(Notes::Id))
            .col(string(Notes::Title))
            .col(text(Notes::Body))
            .col(timestamp_with_time_zone_default_now(Notes::CreatedAt))
            .to_owned();

        m.create_table(stmt).await
    }

    async fn down(&self, m: &SchemaManager) -> Result<(), DbErr> {
        drop_table(m, "notes").await
    }
}

#[derive(DeriveIden)]
enum Notes {
    Table,
    Id,
    Title,
    Body,
    CreatedAt,
}
