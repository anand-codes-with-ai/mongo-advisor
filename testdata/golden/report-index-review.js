// mongo-advisor index changes. Review before running: building an index on a
// large collection takes time and I/O (use rolling builds on replica sets),
// and every index slows writes to its collection.

// Create
// 1. impact 1000
db.getSiblingDB("shop").getCollection("orders").createIndex({ "status": 1, "date": -1 })

// Drop (commented out: hide first, watch for slower queries, then drop)
// shop.orders customer_1: redundant with customer_1_date_-1
// db.getSiblingDB("shop").getCollection("orders").hideIndex("customer_1")
// db.getSiblingDB("shop").getCollection("orders").dropIndex("customer_1")
// shop.orders status_1: redundant once recommendation #1 exists: create it first
// db.getSiblingDB("shop").getCollection("orders").hideIndex("status_1")
// db.getSiblingDB("shop").getCollection("orders").dropIndex("status_1")
// shop.orders coupon_1: unused for 30d 0h
// db.getSiblingDB("shop").getCollection("orders").hideIndex("coupon_1")
// db.getSiblingDB("shop").getCollection("orders").dropIndex("coupon_1")
// shop.orders old_1: unused for 30d 0h
// db.getSiblingDB("shop").getCollection("orders").dropIndex("old_1")
