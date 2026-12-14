package migrations_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
	"livesteam_app/internal/migrations"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/services/livestreams"
)

type legacySQLCommentRow struct {
	ID           uint64
	LivestreamID string
	UserID       string
	Username     string
	Content      string
	CreatedAt    time.Time
}

func mongoMigrationFixture(t *testing.T) (*gorm.DB, *mongo.Collection, models.Livestream) {
	t.Helper()
	dsn, uri := os.Getenv("TEST_MYSQL_DSN"), os.Getenv("TEST_MONGO_URI")
	if dsn == "" || uri == "" {
		t.Skip("set TEST_MYSQL_DSN and TEST_MONGO_URI for Mongo comment migration tests")
	}
	name := "mongo_mig_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{
		DisableForeignKeyConstraintWhenMigrating: true,
		NamingStrategy:                           schema.NamingStrategy{TablePrefix: name + "_"},
		Logger:                                   logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tables, _ := db.Migrator().GetTables()
		for _, table := range tables {
			if strings.HasPrefix(table, name+"_") {
				db.Migrator().DropTable(table)
			}
		}
		sqlDB, _ := db.DB()
		sqlDB.Close()
	})
	if err := db.AutoMigrate(&models.Livestream{}); err != nil {
		t.Fatal(err)
	}
	live := models.Livestream{ID: uuid.NewString(), SellerID: uuid.NewString(), Title: "Mongo migration", Status: "start", StartedAt: time.Now()}
	if err := db.Create(&live).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	collection := client.Database(name).Collection("chat_logs")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		collection.Database().Drop(ctx)
		client.Disconnect(ctx)
	})
	if err := client.Ping(ctx, nil); err != nil {
		t.Fatal(err)
	}
	oldDB, oldCollection := database.DB, database.ChatCollection
	database.DB, database.ChatCollection = db, collection
	t.Cleanup(func() { database.DB, database.ChatCollection = oldDB, oldCollection })
	if err := database.EnsureMongoIndexes(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db, collection, live
}

func TestLegacyCommentsImportToMongoOnce(t *testing.T) {
	db, collection, live := mongoMigrationFixture(t)
	ctx := context.Background()
	table := db.NamingStrategy.TableName("LivestreamComment")
	if err := migrations.MigrateLegacyLivestreamComments(ctx, db, collection); err != nil {
		t.Fatal(err)
	}
	if db.Migrator().HasTable(table) {
		t.Fatal("migration created a legacy SQL table")
	}
	if err := db.Table(table).AutoMigrate(&legacySQLCommentRow{}); err != nil {
		t.Fatal(err)
	}
	old := legacySQLCommentRow{ID: 500, LivestreamID: live.ID, UserID: uuid.NewString(), Username: "old-viewer", Content: "Old history", CreatedAt: time.Now().Add(-24 * time.Hour).Truncate(time.Millisecond)}
	if err := db.Table(table).Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	collection.InsertOne(ctx, bson.M{"_id": models.LiveCommentDocumentID(live.ID, old.ID), "comment_id": "500", "content": "Old archive", "message_type": "livestream_comment"})
	if err := migrations.MigrateLegacyLivestreamComments(ctx, db, collection); err != nil {
		t.Fatal(err)
	}
	items, _, err := livestreams.ListLivestreamComments(ctx, live.ID, 0)
	if err != nil || len(items) != 1 || items[0].ID != 500 || items[0].Content != old.Content || items[0].CreatedAt.UnixMilli() != old.CreatedAt.UnixMilli() {
		t.Fatal("legacy history not preserved", items, err)
	}
	comment, err := livestreams.AddLivestreamComment(ctx, live.ID, uuid.NewString(), "new-viewer", "New Mongo message")
	if err != nil || comment.ID != 501 {
		t.Fatal("Mongo counter did not continue after old SQL IDs", err)
	}
	if _, err := collection.UpdateOne(ctx, bson.M{"_id": items[0].DocumentID}, bson.M{"$set": bson.M{"content": "Mongo is authoritative"}}); err != nil {
		t.Fatal(err)
	}
	if err := migrations.MigrateLegacyLivestreamComments(ctx, db, collection); err != nil {
		t.Fatal(err)
	}
	items, _, err = livestreams.ListLivestreamComments(ctx, live.ID, 0)
	if err != nil || items[0].Content != "Mongo is authoritative" {
		t.Fatal("completed migration reread SQL as the source")
	}
	var rows int64
	if err := db.Table(table).Count(&rows).Error; err != nil || rows != 1 {
		t.Fatal("new comment was written into legacy SQL history", rows, err)
	}
}

func TestLegacyCommentsMigrationRetriesMongoFailure(t *testing.T) {
	db, collection, live := mongoMigrationFixture(t)
	ctx := context.Background()
	table := db.NamingStrategy.TableName("LivestreamComment")
	if err := db.Table(table).AutoMigrate(&legacySQLCommentRow{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Table(table).Create(&legacySQLCommentRow{ID: 8, LivestreamID: live.ID, Username: "viewer", Content: "Legacy", CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if err := collection.Database().RunCommand(ctx, bson.D{{Key: "collMod", Value: collection.Name()}, {Key: "validator", Value: bson.M{"reject": bson.M{"$exists": true}}}}).Err(); err != nil {
		t.Fatal(err)
	}
	if err := migrations.MigrateLegacyLivestreamComments(ctx, db, collection); err == nil {
		t.Fatal("failed import marked complete")
	}
	if err := collection.Database().RunCommand(ctx, bson.D{{Key: "collMod", Value: collection.Name()}, {Key: "validator", Value: bson.M{}}}).Err(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := migrations.MigrateLegacyLivestreamComments(ctx, db, collection); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := collection.CountDocuments(ctx, bson.M{}); err != nil || n != 1 {
		t.Fatal("import replay duplicated/lost history", n, err)
	}
}
