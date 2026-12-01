CREATE INDEX event_annotations_namespace_key ON event_annotations(namespace, key);

CREATE INDEX event_annotations_writer ON event_annotations(writer_id);

CREATE INDEX sources_device_agent ON sources(device_id, agent);

CREATE INDEX sessions_device ON sessions(device_id);
