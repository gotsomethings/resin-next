export type GeoIPStatus = {
  db_mtime: string;
  next_scheduled_update: string;
  /** False when no ASN database is loaded, so ASN/IP-type filters cannot apply. */
  asn_available: boolean;
  asn_db_mtime: string;
  asn_next_update: string;
  /** True when the Anonymous-IP (IP type) database is loaded. */
  ip_type_available: boolean;
  ip_type_db_mtime: string;
  ip_type_next_update: string;
};

export type GeoIPLookupResult = {
  ip: string;
  region: string;
};

export type GeoIPBatchLookupResponse = {
  results: GeoIPLookupResult[];
};

export type GeoIPUpdateResponse = {
  status: string;
};
