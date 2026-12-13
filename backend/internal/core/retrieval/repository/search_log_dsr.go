package repository

import (
	"context"
	"strings"

	"github.com/orkestra/backend/internal/core/retrieval/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// SearchLogDSR is the data-subject and tenant-purge view of retrieval_search_log
// (ADR-0023 D12). Deletes run in bounded batches and return the total.
type SearchLogDSR struct{ coll *mongo.Collection }

func NewSearchLogDSR(db *mongo.Database) *SearchLogDSR {
	return &SearchLogDSR{coll: db.Collection(CollSearchLog)}
}

func userSearchFilter(userUUID string) bson.M {
	return bson.M{"$or": []bson.M{{"userUuid": userUUID}, {"subjects": userSubjectPrefix + userUUID}}}
}

// ListByUserAllTenants returns every row where the user searched or is a
// returned subject, across tenants, oldest first.
func (r *SearchLogDSR) ListByUserAllTenants(ctx context.Context, userUUID string) ([]models.SearchLog, error) {
	//tenantscope:allow dsr: right-of-access/erasure of the subject across every org, invoked only by the compliance DSR pipeline through iface.PIIProducer
	cur, err := r.coll.Find(ctx, userSearchFilter(userUUID), options.Find().SetSort(bson.D{{Key: "createdAt", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var out []models.SearchLog
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteByUserAllTenants deletes every row where the user searched or is a
// returned subject, across tenants.
func (r *SearchLogDSR) DeleteByUserAllTenants(ctx context.Context, userUUID string) (int64, error) {
	return deleteInBatches(ctx, r.coll, userSearchFilter(userUUID), allowDSR)
}

// CountByUserAllTenants counts the rows DeleteByUserAllTenants would delete
// (same filter): one CountDocuments, no scan.
func (r *SearchLogDSR) CountByUserAllTenants(ctx context.Context, userUUID string) (int64, error) {
	//tenantscope:allow dsr: dry-run count of the subject's search-log rows across every org, invoked only by the compliance DSR pipeline through iface.PIIProducerCounter
	return r.coll.CountDocuments(ctx, userSearchFilter(userUUID))
}

// DeleteBySubject deletes the tenant's rows that returned subject.
func (r *SearchLogDSR) DeleteBySubject(ctx context.Context, tenantID, subject string) (int64, error) {
	return deleteInBatches(ctx, r.coll, bson.M{"tenantId": tenantID, "subjects": subject}, allowDSR)
}

// UserRefsByTenant returns the platform users the tenant's rows name: who
// searched, and every "user:<id>" subject a search returned. The tenant
// purge checks them against legal holds before erasing anything.
// The subjects are grouped by an aggregation that keeps only the user ones,
// so a tenant with many other subjects cannot overflow a Distinct reply.
func (r *SearchLogDSR) UserRefsByTenant(ctx context.Context, tenantID string) ([]string, error) {
	//tenantscope:allow system: tenant purge reads the users the purged tenant's search log names, and nothing else
	searchers, err := r.coll.Distinct(ctx, "userUuid", bson.M{"tenantId": tenantID})
	if err != nil {
		return nil, err
	}
	userSubject := bson.M{"$regex": "^" + userSubjectPrefix}
	//tenantscope:allow system: tenant purge reads the user subjects the purged tenant's search log names, and nothing else
	cur, err := r.coll.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"tenantId": tenantID, "subjects": userSubject}}},
		{{Key: "$unwind", Value: "$subjects"}},
		{{Key: "$match", Value: bson.M{"subjects": userSubject}}},
		{{Key: "$group", Value: bson.M{"_id": "$subjects"}}},
	})
	if err != nil {
		return nil, err
	}
	var subjects []struct {
		ID string `bson:"_id"`
	}
	if err := cur.All(ctx, &subjects); err != nil {
		return nil, err
	}
	var out []string
	for _, v := range searchers {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	for _, s := range subjects {
		if id, ok := strings.CutPrefix(s.ID, userSubjectPrefix); ok && id != "" {
			out = append(out, id)
		}
	}
	return out, nil
}

// DeleteByTenant deletes every row of the tenant.
func (r *SearchLogDSR) DeleteByTenant(ctx context.Context, tenantID string) (int64, error) {
	return deleteInBatches(ctx, r.coll, bson.M{"tenantId": tenantID}, allowSystem)
}
