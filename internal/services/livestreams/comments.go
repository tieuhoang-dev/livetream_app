package livestreams

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo/options"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/realtime"
	"livesteam_app/internal/services/common"
)

const commentPageSize = 50

func ListLivestreamComments(ctx context.Context, liveID string, after uint64) ([]models.LivestreamComment, bool, error) {
	if after > math.MaxInt64 {
		return nil, false, errors.New("invalid_pagination")
	}
	// SQL holds the live relationship; comment content is read only from Mongo.
	if err := database.DB.WithContext(ctx).Select("id").Take(&models.Livestream{}, "id = ?", liveID).Error; err != nil {
		return nil, false, common.LookupError(err, "livestream_not_found")
	}
	if database.ChatCollection == nil {
		return nil, false, errors.New("chat_storage_unavailable")
	}
	filter := bson.M{"livestream_id": liveID, "message_type": "livestream_comment", "sequence": bson.M{"$gt": int64(after)}}
	direction, limit := 1, int64(commentPageSize+1)
	if after == 0 {
		direction, limit = -1, commentPageSize
	}
	mongoCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cursor, err := database.ChatCollection.Find(mongoCtx, filter, options.Find().SetSort(bson.D{{Key: "sequence", Value: direction}}).SetLimit(limit))
	if err != nil {
		return nil, false, err
	}
	defer cursor.Close(mongoCtx)
	comments := make([]models.LivestreamComment, 0, limit)
	if err := cursor.All(mongoCtx, &comments); err != nil {
		return nil, false, err
	}
	if after == 0 {
		slices.Reverse(comments)
	}
	hasMore := len(comments) > commentPageSize
	if hasMore {
		comments = comments[:commentPageSize]
	}
	return comments, hasMore, nil
}

func AddLivestreamComment(ctx context.Context, liveID, userID, username, content string) (*models.LivestreamComment, error) {
	content = strings.TrimSpace(content)
	if content == "" || utf8.RuneCountInString(content) > 300 {
		return nil, errors.New("invalid_live_comment")
	}
	if database.ChatCollection == nil {
		return nil, errors.New("chat_storage_unavailable")
	}
	comment := &models.LivestreamComment{
		LivestreamID: liveID, UserID: userID, Username: username, Content: content, MessageType: "livestream_comment",
	}
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var live models.Livestream
		// A shared relational lock blocks EndLivestream (FOR UPDATE) while Mongo saves,
		// without serializing concurrent viewers commenting in the same room.
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id", "status").Take(&live, "id = ?", liveID).Error; err != nil {
			return common.LookupError(err, "livestream_not_found")
		}
		if live.Status != "start" {
			return errors.New("livestream_not_active")
		}
		mongoCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var counter struct{ Value uint64 }
		err := database.ChatCollection.Database().Collection("chat_counters").FindOneAndUpdate(
			mongoCtx, bson.M{"_id": models.LiveCommentCounterID}, bson.M{"$inc": bson.M{"value": int64(1)}},
			options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After),
		).Decode(&counter)
		if err != nil {
			return err
		}
		comment.ID = counter.Value
		comment.DocumentID = models.LiveCommentDocumentID(liveID, comment.ID)
		comment.CreatedAt = time.Now().UTC().Truncate(time.Millisecond)
		_, err = database.ChatCollection.InsertOne(mongoCtx, comment)
		return err
	})
	if err == nil {
		realtime.Bus.Publish("comments:"+liveID, "comment.created", comment)
	}
	return comment, err
}
