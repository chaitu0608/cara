use loco_rs::testing::prelude::*;
use notes_api::app::App;
use serial_test::serial;

#[tokio::test]
#[serial]
async fn unknown_api_path_returns_404_not_frontend() {
    request::<App, _, _>(|request, _ctx| async move {
        let response = request.get("/api/does-not-exist").await;
        assert_eq!(response.status_code(), 404);

        let body = response.text();
        assert!(!body.contains("<title>Notes</title>"));
        assert!(!body.contains("id=\"note-form\""));
    })
    .await;
}

#[tokio::test]
#[serial]
async fn serves_frontend_and_its_assets() {
    request::<App, _, _>(|request, _ctx| async move {
        let index = request.get("/").await;
        assert_eq!(index.status_code(), 200);
        let html = index.text();
        assert!(html.contains("<title>Notes</title>"));
        assert!(html.contains("href=\"/styles.css\""));
        assert!(html.contains("src=\"/app.js\""));

        let styles = request.get("/styles.css").await;
        assert_eq!(styles.status_code(), 200);
        assert!(styles.text().contains("font-family"));

        let script = request.get("/app.js").await;
        assert_eq!(script.status_code(), 200);
        let js = script.text();
        assert!(js.contains("/api/notes"));
        assert!(!js.contains("innerHTML"));
    })
    .await;
}
